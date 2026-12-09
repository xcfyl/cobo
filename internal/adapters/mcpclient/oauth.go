package mcpclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const oauthLoginTTL = 3 * time.Minute

var authParamRe = regexp.MustCompile(`([a-zA-Z0-9_]+)="([^"]*)"`)

func cloneOAuth(in *OAuthConfig) *OAuthConfig {
	if in == nil {
		return nil
	}
	cp := *in
	if len(in.Scopes) > 0 {
		cp.Scopes = append([]string(nil), in.Scopes...)
	}
	return &cp
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func validateOAuthURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Hostname() == "" {
		return errors.New("must be a valid absolute URL")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(parsed.Hostname()) {
			return nil
		}
		return errors.New("must use https (http is allowed only for loopback addresses)")
	default:
		return errors.New("must use https scheme")
	}
}

func normalizeServerURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return strings.TrimRight(strings.TrimSpace(raw), "/")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Fragment = ""
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed.String()
}

func tokenStoreKey(name, serverURL string) string {
	return strings.TrimSpace(name) + "|" + normalizeServerURL(serverURL)
}

// TokenStore persists MCP OAuth PKCE metadata and rotating refresh/access tokens
// inside a private 0600 JSON file (typically ~/.cobo/mcp-tokens.json) so project
// .mcp.json manifests never store live credentials.
type TokenStore struct {
	path string
	mu   sync.Mutex
}

func NewTokenStore(path string) *TokenStore {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	return &TokenStore{path: path}
}

func (s *TokenStore) loadLocked() (map[string]OAuthConfig, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]OAuthConfig{}, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]OAuthConfig{}, nil
	}
	out := map[string]OAuthConfig{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse %s: %w", s.path, err)
	}
	return out, nil
}

func (s *TokenStore) writeLocked(data map[string]OAuthConfig) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".mcp-tokens-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, s.path)
}

func (s *TokenStore) Get(name, serverURL string) (OAuthConfig, bool, error) {
	if s == nil {
		return OAuthConfig{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadLocked()
	if err != nil {
		return OAuthConfig{}, false, err
	}
	tok, ok := m[tokenStoreKey(name, serverURL)]
	return *cloneOAuth(&tok), ok, nil
}

func (s *TokenStore) Save(name, serverURL string, tok OAuthConfig) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadLocked()
	if err != nil {
		m = map[string]OAuthConfig{}
	}
	m[tokenStoreKey(name, serverURL)] = *cloneOAuth(&tok)
	return s.writeLocked(m)
}

func (s *TokenStore) Delete(name, serverURL string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadLocked()
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	key := tokenStoreKey(name, serverURL)
	if _, ok := m[key]; !ok {
		return nil
	}
	delete(m, key)
	return s.writeLocked(m)
}

// Overlay merges persisted OAuth credentials onto cfg without mutating the input.
func (s *TokenStore) Overlay(cfg Server) Server {
	if s == nil || cfg.EffectiveTransport() != "http" || strings.TrimSpace(cfg.URL) == "" {
		return cfg
	}
	stored, ok, err := s.Get(cfg.Name, cfg.URL)
	if err != nil || !ok {
		return cfg
	}
	merged := OAuthConfig{}
	if cfg.OAuth != nil {
		merged = *cloneOAuth(cfg.OAuth)
	}
	if stored.AuthorizationURL != "" && merged.AuthorizationURL == "" {
		merged.AuthorizationURL = stored.AuthorizationURL
	}
	if stored.TokenURL != "" && merged.TokenURL == "" {
		merged.TokenURL = stored.TokenURL
	}
	if stored.RegistrationURL != "" && merged.RegistrationURL == "" {
		merged.RegistrationURL = stored.RegistrationURL
	}
	if stored.Resource != "" && merged.Resource == "" {
		merged.Resource = stored.Resource
	}
	if stored.ClientID != "" && merged.ClientID == "" {
		merged.ClientID = stored.ClientID
	}
	if stored.ClientSecret != "" && merged.ClientSecret == "" {
		merged.ClientSecret = stored.ClientSecret
	}
	if len(merged.Scopes) == 0 && len(stored.Scopes) > 0 {
		merged.Scopes = append([]string(nil), stored.Scopes...)
	}
	if stored.AccessToken != "" {
		merged.AccessToken = stored.AccessToken
	}
	if stored.RefreshToken != "" {
		merged.RefreshToken = stored.RefreshToken
	}
	if stored.ExpiresAt != "" {
		merged.ExpiresAt = stored.ExpiresAt
	}
	cfg.OAuth = &merged
	return cfg
}

// DiscoverOAuth resolves OAuth 2.0 endpoints for a remote Streamable HTTP MCP server
// via RFC 9728 Protected Resource Metadata and RFC 8414 Authorization Server Metadata
// (with OpenID Connect discovery fallback), enforcing HTTPS (except loopback) and PKCE S256.
func DiscoverOAuth(ctx context.Context, httpClient *http.Client, serverURL string, existing *OAuthConfig) (OAuthConfig, error) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	out := OAuthConfig{}
	if existing != nil {
		out = *cloneOAuth(existing)
	}
	if err := validateOAuthURL(serverURL); err != nil {
		return out, fmt.Errorf("invalid MCP server URL: %w", err)
	}
	if out.AuthorizationURL != "" && out.TokenURL != "" {
		if err := validateOAuthURL(out.AuthorizationURL); err != nil {
			return out, fmt.Errorf("invalid authorizationUrl: %w", err)
		}
		if err := validateOAuthURL(out.TokenURL); err != nil {
			return out, fmt.Errorf("invalid tokenUrl: %w", err)
		}
		if out.RegistrationURL != "" {
			if err := validateOAuthURL(out.RegistrationURL); err != nil {
				return out, fmt.Errorf("invalid registrationUrl: %w", err)
			}
		}
		return out, nil
	}

	parsedSrv, err := url.Parse(strings.TrimSpace(serverURL))
	if err != nil {
		return out, err
	}
	origin := parsedSrv.Scheme + "://" + parsedSrv.Host
	var prmCandidates []string
	var headerScopes []string

	probeReq, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(serverURL), nil)
	if err == nil {
		probeReq.Header.Set("Accept", "application/json, text/event-stream")
		if resp, pErr := httpClient.Do(probeReq); pErr == nil {
			for _, hdr := range resp.Header.Values("WWW-Authenticate") {
				for _, m := range authParamRe.FindAllStringSubmatch(hdr, -1) {
					switch strings.ToLower(m[1]) {
					case "resource_metadata":
						if validateOAuthURL(m[2]) == nil {
							prmCandidates = append(prmCandidates, m[2])
						}
					case "scope":
						headerScopes = append(headerScopes, strings.Fields(m[2])...)
					}
				}
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
		}
	}
	cleanPath := strings.TrimRight(parsedSrv.Path, "/")
	if cleanPath != "" {
		prmCandidates = append(prmCandidates, origin+"/.well-known/oauth-protected-resource"+cleanPath)
	}
	prmCandidates = append(prmCandidates, origin+"/.well-known/oauth-protected-resource")

	var issuer string
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	for _, cand := range prmCandidates {
		if fetchJSON(ctx, httpClient, cand, &prm) == nil && len(prm.AuthorizationServers) > 0 {
			issuer = strings.TrimSpace(prm.AuthorizationServers[0])
			if out.Resource == "" && strings.TrimSpace(prm.Resource) != "" {
				out.Resource = strings.TrimSpace(prm.Resource)
			}
			if len(out.Scopes) == 0 && len(headerScopes) == 0 && len(prm.ScopesSupported) > 0 {
				out.Scopes = append([]string(nil), prm.ScopesSupported...)
			}
			break
		}
	}
	if len(out.Scopes) == 0 && len(headerScopes) > 0 {
		out.Scopes = headerScopes
	}
	if issuer == "" {
		issuer = origin + cleanPath
	}
	if err := validateOAuthURL(issuer); err != nil {
		return out, fmt.Errorf("discovered authorization server %q rejected: %w", issuer, err)
	}

	parsedIss, err := url.Parse(issuer)
	if err != nil {
		return out, err
	}
	issOrigin := parsedIss.Scheme + "://" + parsedIss.Host
	issPath := strings.TrimRight(parsedIss.Path, "/")
	var asCandidates []string
	if issPath != "" {
		asCandidates = append(asCandidates,
			issOrigin+"/.well-known/oauth-authorization-server"+issPath,
			issOrigin+"/.well-known/openid-configuration"+issPath,
			strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration",
		)
	} else {
		asCandidates = append(asCandidates,
			issOrigin+"/.well-known/oauth-authorization-server",
			issOrigin+"/.well-known/openid-configuration",
		)
	}

	var meta struct {
		AuthorizationEndpoint         string   `json:"authorization_endpoint"`
		TokenEndpoint                 string   `json:"token_endpoint"`
		RegistrationEndpoint          string   `json:"registration_endpoint"`
		CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
	}
	discovered := false
	for _, cand := range asCandidates {
		if fetchJSON(ctx, httpClient, cand, &meta) == nil && meta.AuthorizationEndpoint != "" && meta.TokenEndpoint != "" {
			discovered = true
			break
		}
	}
	if !discovered {
		return out, fmt.Errorf("failed to discover OAuth endpoints for %s (configure oauth.authorizationUrl and oauth.tokenUrl manually)", serverURL)
	}
	if len(meta.CodeChallengeMethodsSupported) > 0 && !slices.Contains(meta.CodeChallengeMethodsSupported, "S256") {
		return out, errors.New("authorization server does not advertise PKCE S256 support")
	}
	if out.AuthorizationURL == "" {
		out.AuthorizationURL = strings.TrimSpace(meta.AuthorizationEndpoint)
	}
	if out.TokenURL == "" {
		out.TokenURL = strings.TrimSpace(meta.TokenEndpoint)
	}
	if out.RegistrationURL == "" {
		out.RegistrationURL = strings.TrimSpace(meta.RegistrationEndpoint)
	}
	for _, pair := range []struct {
		name string
		u    string
	}{
		{"authorization_endpoint", out.AuthorizationURL},
		{"token_endpoint", out.TokenURL},
		{"registration_endpoint", out.RegistrationURL},
	} {
		if pair.u != "" {
			if err := validateOAuthURL(pair.u); err != nil {
				return out, fmt.Errorf("discovered %s rejected: %w", pair.name, err)
			}
		}
	}
	if out.Resource == "" {
		out.Resource = normalizeServerURL(serverURL)
	}
	return out, nil
}

func fetchJSON(ctx context.Context, httpClient *http.Client, targetURL string, out any) error {
	if err := validateOAuthURL(targetURL); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// RegisterOAuthClient performs RFC 7591 Dynamic Client Registration for a public
// loopback PKCE client and returns client_id plus any optional client_secret.
func RegisterOAuthClient(ctx context.Context, httpClient *http.Client, regURL, redirectURI string, scopes []string) (clientID, clientSecret string, err error) {
	if err := validateOAuthURL(regURL); err != nil {
		return "", "", err
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	payload := map[string]any{
		"client_name":                "Cobo",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	}
	if len(scopes) > 0 {
		payload["scope"] = strings.Join(scopes, " ")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, regURL, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("dynamic client registration: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("dynamic client registration HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var parsed struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", "", fmt.Errorf("decode client registration response: %w", err)
	}
	if strings.TrimSpace(parsed.ClientID) == "" {
		return "", "", errors.New("client registration response missing client_id")
	}
	return strings.TrimSpace(parsed.ClientID), strings.TrimSpace(parsed.ClientSecret), nil
}

func randomBase64URL(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func pkceChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

type OAuthStartResult struct {
	Server      string
	AuthURL     string
	RedirectURI string
	State       string
	ExpiresAt   string
}

type OAuthFlowStatus struct {
	Server string
	State  string
	Status string // "pending", "completed", "failed", "expired"
	Error  string
}

type oauthFlow struct {
	serverName  string
	serverURL   string
	oauth       OAuthConfig
	verifier    string
	state       string
	redirectURI string
	expiresAt   time.Time
	srv         *http.Server
	done        chan struct{}
	once        sync.Once

	mu     sync.Mutex
	status string
	errMsg string
}

func (f *oauthFlow) finish(status, errMsg string) {
	f.once.Do(func() {
		f.mu.Lock()
		f.status = status
		f.errMsg = errMsg
		f.mu.Unlock()
		close(f.done)
		if f.srv != nil {
			go func(s *http.Server) {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = s.Shutdown(ctx)
			}(f.srv)
		}
	})
}

func (f *oauthFlow) snapshot() OAuthFlowStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return OAuthFlowStatus{
		Server: f.serverName,
		State:  f.state,
		Status: f.status,
		Error:  f.errMsg,
	}
}

// OAuthManager coordinates interactive loopback OAuth 2.0 Authorization Code + PKCE
// login flows for remote HTTP MCP servers.
type OAuthManager struct {
	store      *TokenStore
	httpClient *http.Client
	onComplete func(serverName string)
	ttl        time.Duration

	baseCtx    context.Context
	cancelBase context.CancelFunc

	mu    sync.Mutex
	flows map[string]*oauthFlow
}

func NewOAuthManager(store *TokenStore, onComplete func(serverName string)) *OAuthManager {
	ctx, cancel := context.WithCancel(context.Background())
	return &OAuthManager{
		store:      store,
		httpClient: &http.Client{Timeout: 20 * time.Second},
		onComplete: onComplete,
		ttl:        oauthLoginTTL,
		baseCtx:    ctx,
		cancelBase: cancel,
		flows:      map[string]*oauthFlow{},
	}
}

// Start discovers OAuth endpoints (and dynamically registers a public PKCE client if
// clientId is unset), opens a dedicated 127.0.0.1 loopback callback server, and returns
// the browser authorization URL.
func (m *OAuthManager) Start(ctx context.Context, server Server) (OAuthStartResult, error) {
	if m.store == nil {
		return OAuthStartResult{}, errors.New("OAuth token store unavailable (home directory is unset)")
	}
	if server.EffectiveTransport() != "http" || strings.TrimSpace(server.URL) == "" {
		return OAuthStartResult{}, fmt.Errorf("MCP server %q is not a remote HTTP server", server.Name)
	}
	overlaid := m.store.Overlay(server)
	discCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	oauthCfg, err := DiscoverOAuth(discCtx, m.httpClient, server.URL, overlaid.OAuth)
	if err != nil {
		return OAuthStartResult{}, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return OAuthStartResult{}, fmt.Errorf("bind loopback OAuth callback: %w", err)
	}
	redirectURI := fmt.Sprintf("http://%s/oauth/callback", ln.Addr().String())
	if strings.TrimSpace(oauthCfg.ClientID) == "" {
		if strings.TrimSpace(oauthCfg.RegistrationURL) == "" {
			_ = ln.Close()
			return OAuthStartResult{}, fmt.Errorf("MCP server %q requires oauth.clientId (authorization server does not expose a registration_endpoint)", server.Name)
		}
		cid, csec, rErr := RegisterOAuthClient(discCtx, m.httpClient, oauthCfg.RegistrationURL, redirectURI, oauthCfg.Scopes)
		if rErr != nil {
			_ = ln.Close()
			return OAuthStartResult{}, rErr
		}
		oauthCfg.ClientID = cid
		oauthCfg.ClientSecret = csec
	}

	verifier, err := randomBase64URL(32)
	if err != nil {
		_ = ln.Close()
		return OAuthStartResult{}, err
	}
	state, err := randomBase64URL(24)
	if err != nil {
		_ = ln.Close()
		return OAuthStartResult{}, err
	}
	authParsed, err := url.Parse(oauthCfg.AuthorizationURL)
	if err != nil {
		_ = ln.Close()
		return OAuthStartResult{}, err
	}
	q := authParsed.Query()
	q.Set("response_type", "code")
	q.Set("client_id", oauthCfg.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", pkceChallengeS256(verifier))
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	if len(oauthCfg.Scopes) > 0 {
		q.Set("scope", strings.Join(oauthCfg.Scopes, " "))
	}
	if strings.TrimSpace(oauthCfg.Resource) != "" {
		q.Set("resource", strings.TrimSpace(oauthCfg.Resource))
	}
	authParsed.RawQuery = q.Encode()

	flow := &oauthFlow{
		serverName:  server.Name,
		serverURL:   server.URL,
		oauth:       oauthCfg,
		verifier:    verifier,
		state:       state,
		redirectURI: redirectURI,
		expiresAt:   time.Now().UTC().Add(m.ttl),
		done:        make(chan struct{}),
		status:      "pending",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/callback", func(w http.ResponseWriter, r *http.Request) {
		m.handleCallback(flow, w, r)
	})
	flow.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	m.mu.Lock()
	for k, prev := range m.flows {
		if prev.serverName == server.Name {
			prev.finish("expired", "superseded by a newer login attempt")
			delete(m.flows, k)
		}
	}
	m.flows[state] = flow
	m.mu.Unlock()

	go func() {
		if err := flow.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			flow.finish("failed", err.Error())
		}
	}()
	go func() {
		timer := time.NewTimer(m.ttl)
		defer timer.Stop()
		select {
		case <-flow.done:
		case <-m.baseCtx.Done():
			flow.finish("expired", "daemon shut down")
		case <-timer.C:
			flow.finish("expired", "timed out waiting for browser authorization")
		}
	}()

	return OAuthStartResult{
		Server:      server.Name,
		AuthURL:     authParsed.String(),
		RedirectURI: redirectURI,
		State:       state,
		ExpiresAt:   flow.expiresAt.Format(time.RFC3339),
	}, nil
}

func (m *OAuthManager) handleCallback(flow *oauthFlow, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	render := func(code int, title, detail string) {
		w.WriteHeader(code)
		fmt.Fprintf(w, "<!doctype html><html><body style=\"font-family:system-ui,sans-serif;max-width:480px;margin:48px auto;padding:0 16px\"><h2>%s</h2><p>%s</p></body></html>",
			html.EscapeString(title), html.EscapeString(detail))
	}
	gotState := r.URL.Query().Get("state")
	if subtle.ConstantTimeCompare([]byte(gotState), []byte(flow.state)) != 1 {
		render(http.StatusBadRequest, "Authorization rejected", "Invalid OAuth state parameter.")
		return
	}
	if errCode := strings.TrimSpace(r.URL.Query().Get("error")); errCode != "" {
		desc := strings.TrimSpace(r.URL.Query().Get("error_description"))
		msg := errCode
		if desc != "" {
			msg += ": " + desc
		}
		flow.finish("failed", msg)
		render(http.StatusBadRequest, "Authorization failed", msg)
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		flow.finish("failed", "missing authorization code")
		render(http.StatusBadRequest, "Authorization failed", "Callback did not include an authorization code.")
		return
	}
	tok, err := m.exchangeCode(flow, code)
	if err != nil {
		flow.finish("failed", err.Error())
		render(http.StatusBadGateway, "Token exchange failed", err.Error())
		return
	}
	if err := m.store.Save(flow.serverName, flow.serverURL, tok); err != nil {
		flow.finish("failed", "save OAuth token: "+err.Error())
		render(http.StatusInternalServerError, "Failed to save token", err.Error())
		return
	}
	if m.onComplete != nil {
		m.onComplete(flow.serverName)
	}
	flow.finish("completed", "")
	render(http.StatusOK, "Connected to "+flow.serverName, "Authorization complete. You may close this tab and return to Cobo.")
}

func (m *OAuthManager) exchangeCode(flow *oauthFlow, code string) (OAuthConfig, error) {
	ctx, cancel := context.WithTimeout(m.baseCtx, 20*time.Second)
	defer cancel()
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", flow.redirectURI)
	form.Set("client_id", flow.oauth.ClientID)
	form.Set("code_verifier", flow.verifier)
	if flow.oauth.ClientSecret != "" {
		form.Set("client_secret", expandHeaderValue(flow.oauth.ClientSecret))
	}
	if strings.TrimSpace(flow.oauth.Resource) != "" {
		form.Set("resource", strings.TrimSpace(flow.oauth.Resource))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, flow.oauth.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return OAuthConfig{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return OAuthConfig{}, fmt.Errorf("exchange authorization code: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return OAuthConfig{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return OAuthConfig{}, fmt.Errorf("token endpoint HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return OAuthConfig{}, fmt.Errorf("decode token response: %w", err)
	}
	if strings.TrimSpace(parsed.AccessToken) == "" {
		return OAuthConfig{}, errors.New("token response missing access_token")
	}
	out := *cloneOAuth(&flow.oauth)
	out.AccessToken = strings.TrimSpace(parsed.AccessToken)
	if rt := strings.TrimSpace(parsed.RefreshToken); rt != "" {
		out.RefreshToken = rt
	}
	if parsed.ExpiresIn > 0 {
		out.ExpiresAt = time.Now().UTC().Add(time.Duration(parsed.ExpiresIn) * time.Second).Format(time.RFC3339)
	} else {
		out.ExpiresAt = ""
	}
	if sc := strings.Fields(parsed.Scope); len(sc) > 0 {
		out.Scopes = sc
	}
	return out, nil
}

// Wait blocks until the pending OAuth login flow finishes or ctx is cancelled.
func (m *OAuthManager) Wait(ctx context.Context, serverName, state string) (OAuthFlowStatus, error) {
	m.mu.Lock()
	flow, ok := m.flows[strings.TrimSpace(state)]
	m.mu.Unlock()
	if !ok || (serverName != "" && flow.serverName != serverName) {
		return OAuthFlowStatus{}, errors.New("unknown or expired OAuth login session")
	}
	select {
	case <-flow.done:
		return flow.snapshot(), nil
	case <-ctx.Done():
		return flow.snapshot(), ctx.Err()
	}
}

// Close terminates all active OAuth loopback listeners.
func (m *OAuthManager) Close() {
	if m == nil {
		return
	}
	m.cancelBase()
	m.mu.Lock()
	for k, f := range m.flows {
		f.finish("expired", "closed")
		delete(m.flows, k)
	}
	m.mu.Unlock()
}
