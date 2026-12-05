package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
)

type Factory struct{ client *http.Client }

func New() *Factory {
	return &Factory{client: &http.Client{
		Timeout:       3 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type model struct {
	client *http.Client
	p      app.Profile
	key    string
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

func (f *Factory) New(p app.Profile, key string) (agent.Model, error) {
	if p.Protocol != "chat-completions" && p.Protocol != "responses" && p.Protocol != "anthropic" {
		return nil, errors.New("unsupported model protocol")
	}
	return &model{f.client, p, key}, nil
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

func (f *Factory) List(ctx context.Context, p app.Profile, key string) ([]string, error) {
	m := &model{f.client, p, key}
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
	switch m.p.Protocol {
	case "anthropic":
		return m.anthropic(ctx, instructions, history, specs, delta)
	case "responses":
		return m.responses(ctx, instructions, history, specs, delta)
	default:
		return m.chat(ctx, instructions, history, specs, delta)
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
