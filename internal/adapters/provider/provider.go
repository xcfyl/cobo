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
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cobo.local/agent/internal/agent"
	appmodel "cobo.local/agent/internal/app/model"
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

type Factory struct {
	client            *http.Client
	streamIdleTimeout time.Duration
}

func New() *Factory {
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
	}
}

func (f *Factory) idleTimeout() time.Duration {
	if f.streamIdleTimeout > 0 {
		return f.streamIdleTimeout
	}
	return defaultStreamIdleTimeout
}

type model struct {
	client      *http.Client
	p           appmodel.Profile
	key         string
	idleTimeout time.Duration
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

func (f *Factory) New(p appmodel.Profile, key string) (agent.Model, error) {
	if p.Protocol != "chat-completions" && p.Protocol != "responses" && p.Protocol != "anthropic" {
		return nil, errors.New("unsupported model protocol")
	}
	return &model{client: f.client, p: p, key: key, idleTimeout: f.idleTimeout()}, nil
}

// postWithFallback retries a bad request only when the protocol adapter can
// remove an option that the endpoint rejected. It leaves transport retries to the loop.
func (m *model) postWithFallback(ctx context.Context, path string, body any, retries int, fallback func(string) bool) (*http.Response, error) {
	for {
		response, err := m.request(ctx, http.MethodPost, path, body)
		var rejected *agent.ModelError
		if retries == 0 || !errors.As(err, &rejected) || rejected.Status != http.StatusBadRequest || !fallback(strings.ToLower(rejected.Detail)) {
			return response, err
		}
		retries--
	}
}

func (m *model) endpoint(path string) string {
	base := strings.TrimRight(m.p.URL, "/")
	if m.p.Protocol == "anthropic" && !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base + path
}
func (m *model) officialHost() string {
	base, err := url.Parse(m.p.URL)
	if err != nil || base.Scheme != "https" || (base.Port() != "" && base.Port() != "443") {
		return ""
	}
	return strings.ToLower(base.Hostname())
}
func (m *model) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var input io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		input = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, m.endpoint(path), input)
	if err != nil {
		return nil, err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if m.p.Protocol == "anthropic" {
		req.Header.Set("anthropic-version", "2023-06-01")
		if m.key != "" {
			req.Header.Set("x-api-key", m.key)
		}
	} else if m.key != "" {
		req.Header.Set("Authorization", "Bearer "+m.key)
	}
	resp, err := m.client.Do(req)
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
		resp.Body = newIdleTimeoutReadCloser(resp.Body, m.idleTimeout)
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
	if m.key != "" {
		detail = strings.ReplaceAll(detail, m.key, "[redacted]")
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

func (f *Factory) List(ctx context.Context, p appmodel.Profile, key string) ([]string, error) {
	m := &model{client: f.client, p: p, key: key, idleTimeout: f.idleTimeout()}
	out := []string{}
	path := "/models"
	for range 20 {
		resp, err := m.request(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data []struct {
				ID string `json:"id"`
			}
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, model := range page.Data {
			if model.ID != "" {
				out = append(out, model.ID)
			}
		}
		if !page.HasMore || page.LastID == "" || p.Protocol != "anthropic" {
			break
		}
		path = "/models?after_id=" + url.QueryEscape(page.LastID)
	}
	sort.Strings(out)
	return out, nil
}
func (m *model) Generate(ctx context.Context, instructions string, history []agent.Message, specs []agent.Spec, delta func(agent.Fragment)) (agent.Reply, error) {
	var dsmlFilter *dsmlStreamFilter
	streamDelta := delta
	if len(specs) > 0 && delta != nil {
		dsmlFilter = newDSMLStreamFilter(delta)
		streamDelta = dsmlFilter.Push
	}

	var (
		reply agent.Reply
		err   error
	)
	switch m.p.Protocol {
	case "anthropic":
		reply, err = m.anthropic(ctx, instructions, history, specs, streamDelta)
	case "responses":
		reply, err = m.responses(ctx, instructions, history, specs, streamDelta)
	default:
		reply, err = m.chat(ctx, instructions, history, specs, streamDelta)
	}
	if err != nil {
		return reply, err
	}
	if len(specs) > 0 && len(reply.Calls) == 0 && strings.Contains(reply.Text, "DSML") {
		if cleanText, recovered := recoverDSMLCalls(reply.Text, allowedToolSet(specs)); len(recovered) > 0 {
			reply.Text = cleanText
			reply.Calls = recovered
			return reply, nil
		}
	}
	if dsmlFilter != nil {
		dsmlFilter.Flush()
	}
	return reply, nil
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
