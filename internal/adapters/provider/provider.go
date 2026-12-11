package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

const (
	defaultResponseHeaderTimeout = 90 * time.Second
	defaultStreamIdleTimeout     = 120 * time.Second
)

func mapOpenAIReasoningEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high", "max":
		return "high"
	default:
		return ""
	}
}

type streamTimeoutError struct {
	modelErr *agent.ModelError
}

func newStreamTimeoutError(d time.Duration) error {
	return streamTimeoutError{
		modelErr: &agent.ModelError{
			Kind:   agent.ErrTimeout,
			Detail: fmt.Sprintf("provider stream idle for %s", d),
		},
	}
}

func (e streamTimeoutError) Error() string   { return e.modelErr.Error() }
func (e streamTimeoutError) Unwrap() []error { return []error{e.modelErr, context.DeadlineExceeded} }

type idleTimeoutReadCloser struct {
	rc        io.ReadCloser
	timeout   time.Duration
	mu        sync.Mutex
	timer     *time.Timer
	closed    bool
	timedOut  atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

func newIdleTimeoutReadCloser(rc io.ReadCloser, timeout time.Duration) io.ReadCloser {
	if rc == nil || timeout <= 0 {
		return rc
	}
	r := &idleTimeoutReadCloser{rc: rc, timeout: timeout}
	r.mu.Lock()
	r.timer = time.AfterFunc(timeout, r.onTimeout)
	r.mu.Unlock()
	return r
}

func (r *idleTimeoutReadCloser) onTimeout() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.timedOut.Store(true)
	r.mu.Unlock()
	r.closeOnce.Do(func() { r.closeErr = r.rc.Close() })
}

func (r *idleTimeoutReadCloser) reset() {
	r.mu.Lock()
	if !r.closed && r.timer != nil {
		r.timer.Reset(r.timeout)
	}
	r.mu.Unlock()
}

func (r *idleTimeoutReadCloser) Read(p []byte) (int, error) {
	if r.timedOut.Load() {
		return 0, newStreamTimeoutError(r.timeout)
	}
	n, err := r.rc.Read(p)
	if n > 0 {
		r.reset()
	}
	if err != nil && !errors.Is(err, io.EOF) && r.timedOut.Load() {
		return n, newStreamTimeoutError(r.timeout)
	}
	return n, err
}

func (r *idleTimeoutReadCloser) Close() error {
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
	}
	r.closed = true
	r.mu.Unlock()
	r.closeOnce.Do(func() { r.closeErr = r.rc.Close() })
	return r.closeErr
}

// Factory constructs agent.Model instances from registered WireProtocols,
// declarative Compat presets, and opt-in Middleware codecs.
type Factory struct {
	client            *http.Client
	streamIdleTimeout time.Duration
	cache             *compatCache
	middleware        []Middleware
}

func New(middlewares ...Middleware) *Factory {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.ResponseHeaderTimeout = defaultResponseHeaderTimeout
	return &Factory{
		client: &http.Client{
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		streamIdleTimeout: defaultStreamIdleTimeout,
		cache:             newCompatCache(),
		middleware:        middlewares,
	}
}

func (f *Factory) idleTimeout() time.Duration {
	if f.streamIdleTimeout > 0 {
		return f.streamIdleTimeout
	}
	return defaultStreamIdleTimeout
}

func (f *Factory) compatStore() *compatCache {
	if f.cache == nil {
		f.cache = newCompatCache()
	}
	return f.cache
}

func (f *Factory) httpTransport() *transport {
	return &transport{
		client:      f.client,
		idleTimeout: f.idleTimeout(),
	}
}

// New resolves the wire protocol, merges declarative Compat defaults/presets/
// learned capabilities/user overrides, and wraps the model only with explicitly
// selected codec or factory middlewares.
func (f *Factory) New(p appmodel.Profile, key string) (agent.Model, error) {
	proto, ok := LookupProtocol(p.Protocol)
	if !ok {
		return nil, errors.New("unsupported model protocol")
	}
	cache := f.compatStore()
	compat := resolveCompat(p, cache.get(compatCacheKey(p)))
	m := proto.Build(f.httpTransport(), p, compat, cache, key)
	if compat.ToolCallCodec != "" {
		if mw, ok := LookupToolCallCodec(compat.ToolCallCodec); ok {
			m = mw(m)
		}
	}
	for i := len(f.middleware) - 1; i >= 0; i-- {
		if f.middleware[i] != nil {
			m = f.middleware[i](m)
		}
	}
	return m, nil
}

// List queries the provider's model listing endpoint via its registered WireProtocol.
func (f *Factory) List(ctx context.Context, p appmodel.Profile, key string) ([]string, error) {
	proto, ok := LookupProtocol(p.Protocol)
	if !ok {
		return nil, errors.New("unsupported model protocol")
	}
	compat := resolveCompat(p, nil)
	return proto.ListModels(ctx, f.httpTransport(), p, compat, key)
}

// transport is the protocol-agnostic HTTP/SSE request layer shared by all WireProtocols.
type transport struct {
	client      *http.Client
	idleTimeout time.Duration
}

type requestHeaders struct {
	setHeader func(req *http.Request)
	redactKey string
}

func retryAfter(header string) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	if secs, err := strconv.Atoi(header); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if at, err := http.ParseTime(header); err == nil {
		if d := time.Until(at); d > 0 {
			return d
		}
	}
	return 0
}

func (t *transport) postWithFallback(ctx context.Context, fullURL string, headers requestHeaders, body any, retries int, fallback func(string) bool) (*http.Response, error) {
	for {
		response, err := t.do(ctx, http.MethodPost, fullURL, headers, body)
		var rejected *agent.ModelError
		if retries == 0 || !errors.As(err, &rejected) || rejected.Status != http.StatusBadRequest || !fallback(strings.ToLower(rejected.Detail)) {
			return response, err
		}
		retries--
	}
}

func (t *transport) do(ctx context.Context, method, fullURL string, headers requestHeaders, body any) (*http.Response, error) {
	var input io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		input = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, input)
	if err != nil {
		return nil, err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if headers.setHeader != nil {
		headers.setHeader(req)
	}
	resp, err := t.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		kind := agent.ErrUnavailable
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			kind = agent.ErrTimeout
		}
		return nil, &agent.ModelError{Kind: kind, Detail: err.Error()}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		resp.Body = newIdleTimeoutReadCloser(resp.Body, t.idleTimeout)
		return resp, nil
	}
	defer resp.Body.Close()
	var message struct {
		Error struct {
			Message string
			Code    any
			Type    string
		}
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&message)
	detail := strings.TrimSpace(message.Error.Message)
	if headers.redactKey != "" {
		detail = strings.ReplaceAll(detail, headers.redactKey, "[redacted]")
	}
	if len(detail) > 600 {
		detail = strings.ToValidUTF8(detail[:600], "") + "…"
	}
	kind := agent.ErrProtocol
	switch resp.StatusCode {
	case 401, 403:
		kind = agent.ErrAuth
	case 404:
		kind = agent.ErrNotFound
	case 408:
		kind = agent.ErrTimeout
	case 429:
		kind = agent.ErrRateLimit
	default:
		if resp.StatusCode >= 500 {
			kind = agent.ErrUnavailable
		}
	}
	lower := strings.ToLower(detail)
	if (resp.StatusCode == 400 || resp.StatusCode == 413) &&
		(strings.Contains(lower, "context") || strings.Contains(lower, "prompt is too long") || strings.Contains(lower, "token limit")) {
		kind = agent.ErrContextOverflow
	}
	return nil, &agent.ModelError{
		Kind:       kind,
		Status:     resp.StatusCode,
		Detail:     detail,
		RetryAfter: retryAfter(resp.Header.Get("Retry-After")),
	}
}

func bearerHeaders(key string, extra map[string]string) requestHeaders {
	return requestHeaders{
		redactKey: key,
		setHeader: func(req *http.Request) {
			if key != "" {
				req.Header.Set("Authorization", "Bearer "+key)
			}
			for k, v := range extra {
				req.Header.Set(k, v)
			}
		},
	}
}

func stream(r io.Reader, receive func(string) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 8192), 2<<20)
	var chunk strings.Builder
	flush := func() error {
		if chunk.Len() == 0 {
			return nil
		}
		packet := chunk.String()
		chunk.Reset()
		return receive(packet)
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			if chunk.Len() != 0 {
				chunk.WriteByte('\n')
			}
			chunk.WriteString(strings.TrimPrefix(data, " "))
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return flush()
}
