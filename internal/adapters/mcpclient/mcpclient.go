package mcpclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	toolChars = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
	envVarRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

type OAuthConfig struct {
	AuthorizationURL string   `json:"authorizationUrl,omitempty"`
	TokenURL         string   `json:"tokenUrl,omitempty"`
	RegistrationURL  string   `json:"registrationUrl,omitempty"`
	Resource         string   `json:"resource,omitempty"`
	ClientID         string   `json:"clientId,omitempty"`
	ClientSecret     string   `json:"clientSecret,omitempty"`
	RefreshToken     string   `json:"refreshToken,omitempty"`
	Scopes           []string `json:"scopes,omitempty"`
	AccessToken      string   `json:"accessToken,omitempty"`
	ExpiresAt        string   `json:"expiresAt,omitempty"`
}

type Server struct {
	Name      string                   `json:"name"`
	Transport string                   `json:"transport,omitempty"` // "stdio" (default) or "http"
	Enabled   *bool                    `json:"enabled,omitempty"`   // nil or true = enabled
	Command   string                   `json:"command,omitempty"`
	Args      []string                 `json:"args,omitempty"`
	Env       map[string]string        `json:"env,omitempty"`
	URL       string                   `json:"url,omitempty"`
	Headers   map[string]string        `json:"headers,omitempty"`
	OAuth     *OAuthConfig             `json:"oauth,omitempty"`
	Source    string                   `json:"source,omitempty"`
	Sandbox   workspace.CommandOptions `json:"-"`
}

func (s Server) sandboxOptions() workspace.CommandOptions {
	opts := s.Sandbox
	if opts.Sandbox == "" {
		opts.Sandbox = workspace.ModeWorkspaceWrite
	}
	return opts
}

func (s Server) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

func (s Server) EffectiveTransport() string {
	t := strings.ToLower(strings.TrimSpace(s.Transport))
	if t == "http" || t == "streamable-http" || t == "streamable_http" {
		return "http"
	}
	if t == "" && strings.TrimSpace(s.URL) != "" {
		return "http"
	}
	return "stdio"
}

func (s Server) Validate() error {
	name := strings.TrimSpace(s.Name)
	if name == "" {
		return errors.New("give each MCP server a name")
	}
	switch s.EffectiveTransport() {
	case "http":
		rawURL := strings.TrimSpace(s.URL)
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return fmt.Errorf("MCP server %q requires a valid http(s) URL", name)
		}
		if s.OAuth != nil {
			for _, pair := range []struct {
				label string
				val   string
			}{
				{"authorizationUrl", s.OAuth.AuthorizationURL},
				{"tokenUrl", s.OAuth.TokenURL},
				{"registrationUrl", s.OAuth.RegistrationURL},
			} {
				if strings.TrimSpace(pair.val) == "" {
					continue
				}
				if err := validateOAuthURL(pair.val); err != nil {
					return fmt.Errorf("MCP server %q OAuth %s: %w", name, pair.label, err)
				}
			}
		}
	default:
		if s.IsEnabled() && strings.TrimSpace(s.Command) == "" {
			return fmt.Errorf("stdio MCP server %q requires a command", name)
		}
	}
	return nil
}

type Status struct {
	Name          string   `json:"name"`
	Transport     string   `json:"transport"`
	Source        string   `json:"source,omitempty"`
	Enabled       bool     `json:"enabled"`
	Healthy       bool     `json:"healthy"`
	Tools         []string `json:"tools,omitempty"`
	ResourceCount int      `json:"resourceCount,omitempty"`
	PromptCount   int      `json:"promptCount,omitempty"`
	Authenticated bool     `json:"authenticated,omitempty"`
	Error         string   `json:"error,omitempty"`
	LatencyMs     int64    `json:"latencyMs,omitempty"`
}

// SanitizeServerName produces the underscore-free server segment used in
// qualified MCP tool names (mcp_<server>_<tool>_<8hex>).
func SanitizeServerName(name string) string {
	s := toolChars.ReplaceAllString(strings.TrimSpace(name), "-")
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "mcp"
	}
	return s
}

func QualifiedToolName(serverName, originalTool string) string {
	safeServer := SanitizeServerName(serverName)
	safeTool := strings.Trim(toolChars.ReplaceAllString(strings.TrimSpace(originalTool), "_"), "_")
	if safeTool == "" {
		safeTool = "tool"
	}
	qualified := "mcp_" + safeServer + "_" + safeTool
	if len(qualified) > 53 {
		qualified = qualified[:53]
	}
	sum := sha256.Sum256([]byte(originalTool))
	return qualified + fmt.Sprintf("_%x", sum[:4])
}

// LoadProjectConfig loads optional project-scoped MCP server definitions from
// <workspace>/.mcp.json and <workspace>/.cobo/mcp.json (.cobo/mcp.json takes precedence).
// Supports both {"servers":[...]} and {"mcpServers":{"name":{...}}}.
func LoadProjectConfig(workspace string) ([]Server, error) {
	if strings.TrimSpace(workspace) == "" {
		return nil, nil
	}
	var merged []Server
	for _, path := range []string{
		filepath.Join(workspace, ".mcp.json"),
		filepath.Join(workspace, ".cobo", "mcp.json"),
	} {
		items, err := loadConfigFile(path)
		if err != nil {
			return nil, err
		}
		if len(items) > 0 {
			merged = Merge(merged, items)
		}
	}
	return merged, nil
}

func loadConfigFile(path string) ([]Server, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var doc struct {
		Servers    []Server          `json:"servers"`
		MCPServers map[string]Server `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	var out []Server
	seen := map[string]bool{}
	for _, s := range doc.Servers {
		s.Name = strings.TrimSpace(s.Name)
		if s.Name == "" {
			continue
		}
		s.Source = "project"
		seen[s.Name] = true
		out = append(out, s)
	}
	if len(doc.MCPServers) > 0 {
		names := make([]string, 0, len(doc.MCPServers))
		for name := range doc.MCPServers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			s := doc.MCPServers[name]
			if strings.TrimSpace(s.Name) == "" {
				s.Name = strings.TrimSpace(name)
			}
			if s.Name == "" || seen[s.Name] {
				continue
			}
			s.Source = "project"
			out = append(out, s)
		}
	}
	return out, nil
}

// Merge combines global and project MCP server lists. Project definitions with
// the same Name override global ones (including disabling them).
func Merge(global, project []Server) []Server {
	out := make([]Server, 0, len(global)+len(project))
	index := make(map[string]int, len(global)+len(project))
	for _, s := range global {
		s.Name = strings.TrimSpace(s.Name)
		if s.Name == "" {
			continue
		}
		if s.Source == "" {
			s.Source = "global"
		}
		if pos, ok := index[s.Name]; ok {
			out[pos] = s
		} else {
			index[s.Name] = len(out)
			out = append(out, s)
		}
	}
	for _, s := range project {
		s.Name = strings.TrimSpace(s.Name)
		if s.Name == "" {
			continue
		}
		s.Source = "project"
		if pos, ok := index[s.Name]; ok {
			out[pos] = s
		} else {
			index[s.Name] = len(out)
			out = append(out, s)
		}
	}
	return out
}

type remoteTool struct {
	spec agent.Spec
	run  func(context.Context, agent.Invocation) (agent.Result, error)
}

func (t remoteTool) Spec() agent.Spec { return t.spec }
func (t remoteTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return t.run(ctx, inv)
}

func expandHeaderValue(v string) string {
	return envVarRef.ReplaceAllStringFunc(v, func(match string) string {
		sub := envVarRef.FindStringSubmatch(match)
		if len(sub) == 2 {
			return os.Getenv(sub[1])
		}
		return match
	})
}

type authTransport struct {
	base       http.RoundTripper
	serverName string
	headers    map[string]string
	oauth      *OAuthConfig
	onRefresh  func(OAuthConfig)

	mu           sync.Mutex
	accessToken  string
	refreshToken string
	expiresAt    time.Time
}

func newAuthTransport(serverName string, headers map[string]string, oauth *OAuthConfig, onRefresh func(OAuthConfig)) *authTransport {
	t := &authTransport{
		base:       http.DefaultTransport,
		serverName: serverName,
		headers:    headers,
		oauth:      cloneOAuth(oauth),
		onRefresh:  onRefresh,
	}
	if oauth != nil {
		t.accessToken = strings.TrimSpace(oauth.AccessToken)
		t.refreshToken = strings.TrimSpace(oauth.RefreshToken)
		if oauth.ExpiresAt != "" {
			if ts, err := time.Parse(time.RFC3339, oauth.ExpiresAt); err == nil {
				t.expiresAt = ts
			}
		}
	}
	return t
}

func (t *authTransport) token(ctx context.Context, forceRefresh bool) (string, error) {
	t.mu.Lock()
	if !forceRefresh && t.accessToken != "" && (t.expiresAt.IsZero() || time.Now().Add(30*time.Second).Before(t.expiresAt)) {
		tok := t.accessToken
		t.mu.Unlock()
		return tok, nil
	}
	authURL := strings.TrimSpace(t.oauth.AuthorizationURL)
	tokenURL := strings.TrimSpace(t.oauth.TokenURL)
	clientID := strings.TrimSpace(t.oauth.ClientID)
	clientSecret := strings.TrimSpace(t.oauth.ClientSecret)
	refreshTok := t.refreshToken
	resource := strings.TrimSpace(t.oauth.Resource)
	scopes := append([]string(nil), t.oauth.Scopes...)
	t.mu.Unlock()

	if tokenURL == "" || clientID == "" || (refreshTok == "" && clientSecret == "" && authURL != "") {
		return "", fmt.Errorf("MCP server %q requires OAuth sign-in (run: cobo mcp login %s)", t.serverName, t.serverName)
	}
	form := url.Values{}
	if refreshTok != "" {
		form.Set("grant_type", "refresh_token")
		form.Set("refresh_token", refreshTok)
	} else {
		form.Set("grant_type", "client_credentials")
	}
	form.Set("client_id", clientID)
	if clientSecret != "" {
		form.Set("client_secret", expandHeaderValue(clientSecret))
	}
	if len(scopes) > 0 {
		form.Set("scope", strings.Join(scopes, " "))
	}
	if resource != "" {
		form.Set("resource", resource)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return "", fmt.Errorf("oauth token request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("oauth token endpoint HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode oauth token response: %w", err)
	}
	if strings.TrimSpace(parsed.AccessToken) == "" {
		return "", errors.New("oauth token response missing access_token")
	}

	t.mu.Lock()
	t.accessToken = strings.TrimSpace(parsed.AccessToken)
	if strings.TrimSpace(parsed.RefreshToken) != "" {
		t.refreshToken = strings.TrimSpace(parsed.RefreshToken)
	}
	if parsed.ExpiresIn > 0 {
		t.expiresAt = time.Now().UTC().Add(time.Duration(parsed.ExpiresIn) * time.Second)
	} else {
		t.expiresAt = time.Time{}
	}
	updated := *cloneOAuth(t.oauth)
	updated.AccessToken = t.accessToken
	updated.RefreshToken = t.refreshToken
	if !t.expiresAt.IsZero() {
		updated.ExpiresAt = t.expiresAt.Format(time.RFC3339)
	} else {
		updated.ExpiresAt = ""
	}
	tok := t.accessToken
	onRefresh := t.onRefresh
	t.mu.Unlock()

	if onRefresh != nil {
		onRefresh(updated)
	}
	return tok, nil
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var bodyBytes []byte
	if t.oauth != nil && req.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	cloneWithBody := func() *http.Request {
		r := req.Clone(req.Context())
		if bodyBytes != nil {
			r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			r.ContentLength = int64(len(bodyBytes))
		}
		for k, v := range t.headers {
			r.Header.Set(k, expandHeaderValue(v))
		}
		return r
	}

	first := cloneWithBody()
	if t.oauth != nil {
		tok, err := t.token(req.Context(), false)
		if err != nil {
			return nil, err
		}
		first.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := t.base.RoundTrip(first)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || t.oauth == nil {
		return resp, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	tok, err := t.token(req.Context(), true)
	if err != nil {
		return nil, err
	}
	retry := cloneWithBody()
	retry.Header.Set("Authorization", "Bearer "+tok)
	return t.base.RoundTrip(retry)
}

type connectOptions struct {
	enablePush         bool
	onToolsChanged     func()
	onResourcesChanged func()
	onPromptsChanged   func()
	onTokenRefresh     func(OAuthConfig)
}

func renderMCPContent(items []mcp.Content) (string, []agent.Attachment) {
	var b strings.Builder
	var attachments []agent.Attachment
	for _, c := range items {
		switch item := c.(type) {
		case *mcp.TextContent:
			b.WriteString(item.Text)
			if !strings.HasSuffix(item.Text, "\n") {
				b.WriteByte('\n')
			}
		case *mcp.ImageContent:
			if len(item.Data) > 0 && len(item.Data) <= maxMCPResourceImageBytes && item.MIMEType != "" {
				attachments = append(attachments, agent.Attachment{
					Kind:     "image",
					MimeType: item.MIMEType,
					Data:     base64.StdEncoding.EncodeToString(item.Data),
				})
				fmt.Fprintf(&b, "[image returned: %s (%d bytes)]\n", item.MIMEType, len(item.Data))
			}
		case *mcp.EmbeddedResource:
			if item.Resource == nil {
				continue
			}
			text, atts := renderResourceContents([]*mcp.ResourceContents{item.Resource})
			if text != "" {
				fmt.Fprintf(&b, "[resource: %s]\n%s", item.Resource.URI, text)
				if !strings.HasSuffix(text, "\n") {
					b.WriteByte('\n')
				}
			}
			attachments = append(attachments, atts...)
		}
	}
	return b.String(), attachments
}

func listSessionTools(ctx context.Context, serverName string, session *mcp.ClientSession) ([]string, []agent.Tool, error) {
	var toolNames []string
	var tools []agent.Tool
	for found, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, nil, fmt.Errorf("MCP %s list tools: %w", serverName, err)
		}
		schema, err := json.Marshal(found.InputSchema)
		if err != nil {
			return nil, nil, err
		}
		original := found.Name
		toolNames = append(toolNames, original)
		qualified := QualifiedToolName(serverName, original)
		effect := agent.External
		destructive := false
		if found.Annotations != nil {
			if found.Annotations.ReadOnlyHint {
				effect = agent.ReadOnly
			} else if found.Annotations.DestructiveHint != nil && *found.Annotations.DestructiveHint {
				destructive = true
			}
		}
		desc := found.Description
		if destructive && !strings.Contains(strings.ToLower(desc), "destructive") {
			if strings.TrimSpace(desc) == "" {
				desc = "[destructive]"
			} else {
				desc = strings.TrimSpace(desc) + " [destructive]"
			}
		}
		spec := agent.Spec{
			Name:        qualified,
			Description: desc,
			Schema:      schema,
			Effect:      effect,
			Destructive: destructive,
		}
		tools = append(tools, remoteTool{spec: spec, run: func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
			callCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			res, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: original, Arguments: inv.Args})
			if err != nil {
				return agent.Result{}, err
			}
			text, attachments := renderMCPContent(res.Content)
			var b strings.Builder
			b.WriteString(text)
			if res.StructuredContent != nil {
				data, err := json.Marshal(res.StructuredContent)
				if err != nil {
					return agent.Result{Text: b.String(), Attachments: attachments}, err
				}
				b.Write(data)
			}
			if res.IsError {
				return agent.Result{Text: b.String(), Attachments: attachments}, fmt.Errorf("MCP tool reported an error")
			}
			return agent.Result{Text: b.String(), Attachments: attachments}, nil
		}})
	}
	return toolNames, tools, nil
}

func connectOne(ctx context.Context, dir string, cfg Server) (*mcp.ClientSession, []string, []agent.Tool, error) {
	return connectOneWithOptions(ctx, dir, cfg, connectOptions{})
}

func connectOneWithOptions(ctx context.Context, dir string, cfg Server, copts connectOptions) (*mcp.ClientSession, []string, []agent.Tool, error) {
	clientOpts := &mcp.ClientOptions{}
	if copts.onToolsChanged != nil {
		cb := copts.onToolsChanged
		clientOpts.ToolListChangedHandler = func(context.Context, *mcp.ToolListChangedRequest) { cb() }
	}
	if copts.onResourcesChanged != nil {
		cb := copts.onResourcesChanged
		clientOpts.ResourceListChangedHandler = func(context.Context, *mcp.ResourceListChangedRequest) { cb() }
	}
	if copts.onPromptsChanged != nil {
		cb := copts.onPromptsChanged
		clientOpts.PromptListChangedHandler = func(context.Context, *mcp.PromptListChangedRequest) { cb() }
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "cobo", Version: "0.2.0"}, clientOpts)
	dial, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var transport mcp.Transport
	switch cfg.EffectiveTransport() {
	case "http":
		httpClient := &http.Client{
			Transport: newAuthTransport(cfg.Name, cfg.Headers, cfg.OAuth, copts.onTokenRefresh),
		}
		transport = &mcp.StreamableClientTransport{
			Endpoint:             strings.TrimSpace(cfg.URL),
			HTTPClient:           httpClient,
			DisableStandaloneSSE: !copts.enablePush,
		}
	default:
		var err error
		transport, err = stdioTransport(dir, cfg)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("MCP %s: %w", cfg.Name, err)
		}
	}

	session, err := client.Connect(dial, transport, nil)
	if err != nil {
		if cfg.EffectiveTransport() == "http" && strings.Contains(strings.ToLower(err.Error()), "401") {
			return nil, nil, nil, fmt.Errorf("MCP %s: unauthorized — run `cobo mcp login %s` to sign in (%w)", cfg.Name, cfg.Name, err)
		}
		return nil, nil, nil, fmt.Errorf("MCP %s: %w", cfg.Name, err)
	}
	var toolNames []string
	var tools []agent.Tool
	if initRes := session.InitializeResult(); initRes == nil || initRes.Capabilities == nil || initRes.Capabilities.Tools != nil {
		toolNames, tools, err = listSessionTools(dial, cfg.Name, session)
		if err != nil {
			_ = session.Close()
			return nil, nil, nil, err
		}
	}
	return session, toolNames, tools, nil
}

func stdioTransport(dir string, cfg Server) (mcp.Transport, error) {
	removeDir := func() {}
	if dir == "" {
		tmp, err := os.MkdirTemp("", "cobo-mcp-*")
		if err != nil {
			return nil, err
		}
		dir = tmp
		removeDir = func() { _ = os.RemoveAll(tmp) }
	}
	opts := cfg.sandboxOptions()
	opts.Env = make(map[string]string, len(cfg.Env))
	for key, value := range cfg.Env {
		if cfg.Source != "project" {
			value = expandHeaderValue(value)
		}
		opts.Env[key] = value
	}
	// The connection, not the initialization timeout, owns the subprocess.
	cmd, cleanup, err := workspace.NewCommandWithOptions(context.Background(), dir, dir, cfg.Command, cfg.Args, opts)
	if err != nil {
		removeDir()
		return nil, err
	}
	cmd.Stderr = io.Discard
	return &stdioSandboxTransport{
		CommandTransport: &mcp.CommandTransport{Command: cmd},
		cleanup: func() {
			cleanup()
			removeDir()
		},
	}, nil
}

type stdioSandboxTransport struct {
	*mcp.CommandTransport
	cleanup func()
}

func (t *stdioSandboxTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.CommandTransport.Connect(ctx)
	if err != nil {
		t.cleanup()
		return nil, err
	}
	return stdioSandboxConnection{Connection: conn, close: sync.OnceValue(func() error {
		defer t.cleanup()
		return conn.Close()
	})}, nil
}

type stdioSandboxConnection struct {
	mcp.Connection
	close func() error
}

func (c stdioSandboxConnection) Close() error { return c.close() }

// Connect starts one MCP server (stdio or HTTP), discovers its tools under the
// service namespace, and returns them together with a cleanup closure.
func Connect(ctx context.Context, dir string, cfg Server) ([]agent.Tool, func(), error) {
	if !cfg.IsEnabled() {
		return nil, nil, nil
	}
	if cfg.EffectiveTransport() == "stdio" && strings.TrimSpace(cfg.Command) == "" {
		return nil, nil, nil
	}
	if cfg.EffectiveTransport() == "http" && strings.TrimSpace(cfg.URL) == "" {
		return nil, nil, nil
	}
	session, _, tools, err := connectOne(ctx, dir, cfg)
	if err != nil {
		return nil, nil, err
	}
	return tools, func() { _ = session.Close() }, nil
}

// ConnectAll connects to every enabled MCP server in servers and returns all
// discovered tools plus a combined cleanup closure.
func ConnectAll(ctx context.Context, dir string, servers []Server) ([]agent.Tool, func(), error) {
	var allTools []agent.Tool
	var closers []func()
	cleanup := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}
	for _, cfg := range servers {
		if !cfg.IsEnabled() {
			continue
		}
		if cfg.EffectiveTransport() == "stdio" && strings.TrimSpace(cfg.Command) == "" {
			continue
		}
		if cfg.EffectiveTransport() == "http" && strings.TrimSpace(cfg.URL) == "" {
			continue
		}
		tools, closeOne, err := Connect(ctx, dir, cfg)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		if closeOne != nil {
			closers = append(closers, closeOne)
		}
		allTools = append(allTools, tools...)
	}
	return allTools, cleanup, nil
}

// HealthCheck probes each configured MCP server and reports connectivity,
// latency, and discovered tool/resource/prompt counts.
func HealthCheck(ctx context.Context, dir string, servers []Server) []Status {
	return HealthCheckWithTokens(ctx, dir, servers, nil)
}

// HealthCheckWithTokens probes each configured MCP server while overlaying any
// stored OAuth tokens from store (and persisting rotated refresh tokens).
func HealthCheckWithTokens(ctx context.Context, dir string, servers []Server, store *TokenStore) []Status {
	statuses := make([]Status, 0, len(servers))
	for _, rawCfg := range servers {
		cfg := rawCfg
		var onRefresh func(OAuthConfig)
		if store != nil {
			cfg = store.Overlay(rawCfg)
			name, rawURL := rawCfg.Name, rawCfg.URL
			onRefresh = func(tok OAuthConfig) { _ = store.Save(name, rawURL, tok) }
		}
		st := Status{
			Name:          cfg.Name,
			Transport:     cfg.EffectiveTransport(),
			Source:        cfg.Source,
			Enabled:       cfg.IsEnabled(),
			Authenticated: cfg.OAuth != nil && (strings.TrimSpace(cfg.OAuth.AccessToken) != "" || strings.TrimSpace(cfg.OAuth.RefreshToken) != ""),
		}
		if !cfg.IsEnabled() {
			statuses = append(statuses, st)
			continue
		}
		start := time.Now()
		session, names, _, err := connectOneWithOptions(ctx, dir, cfg, connectOptions{onTokenRefresh: onRefresh})
		st.LatencyMs = time.Since(start).Milliseconds()
		if err != nil {
			st.Error = err.Error()
		} else {
			st.Healthy = true
			st.Tools = names
			if resList, _, rErr := listSessionResources(ctx, cfg.Name, session); rErr == nil {
				st.ResourceCount = len(resList)
			}
			if promptList, pErr := listSessionPrompts(ctx, cfg.Name, session); pErr == nil {
				st.PromptCount = len(promptList)
			}
			_ = session.Close()
		}
		statuses = append(statuses, st)
	}
	return statuses
}
