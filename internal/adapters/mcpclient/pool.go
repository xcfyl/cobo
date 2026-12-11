package mcpclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type pooledEntry struct {
	key               string
	name              string
	session           *mcp.ClientSession
	tools             []agent.Tool
	toolGen           uint64
	dirtyTools        bool
	refreshingTools   bool
	resources         []Resource
	templates         []ResourceTemplate
	hasResourcesCache bool
	dirtyResources    bool
	prompts           []Prompt
	hasPromptsCache   bool
	dirtyPrompts      bool
	lastUsed          time.Time
	refs              int
}

// Bundle holds leased MCP tools and read-only resource accessors backed by live
// pooled (or ephemeral) MCP sessions for the lifetime of one run.
type Bundle struct {
	Tools        []agent.Tool
	HasResources bool
	pool         *Pool
	sessions     []leasedSession
}

type leasedSession struct {
	key     string
	name    string
	session *mcp.ClientSession
}

// ListResources returns resources and URI templates across the bundle's leased sessions.
func (b *Bundle) ListResources(ctx context.Context, serverFilter string) ResourceList {
	if b == nil {
		return ResourceList{}
	}
	filter := strings.TrimSpace(serverFilter)
	var out ResourceList
	for _, ls := range b.sessions {
		if filter != "" && ls.name != filter {
			continue
		}
		if !sessionSupportsResources(ls.session) {
			continue
		}
		res, tmpl, err := b.listOneResources(ctx, ls)
		if err != nil {
			out.Warnings = append(out.Warnings, err.Error())
			continue
		}
		out.Resources = append(out.Resources, res...)
		out.Templates = append(out.Templates, tmpl...)
	}
	sortResourceList(&out)
	return out
}

func (b *Bundle) listOneResources(ctx context.Context, ls leasedSession) ([]Resource, []ResourceTemplate, error) {
	if b.pool != nil && ls.key != "" {
		return b.pool.listEntryResources(ctx, ls.key, ls.name, ls.session)
	}
	return listSessionResources(ctx, ls.name, ls.session)
}

// ReadResource reads uri from the named MCP server inside this leased bundle.
func (b *Bundle) ReadResource(ctx context.Context, serverName, uri string) (string, string, []agent.Attachment, error) {
	if b == nil {
		return "", "", nil, fmt.Errorf("MCP server %q is not connected", serverName)
	}
	target := strings.TrimSpace(serverName)
	for _, ls := range b.sessions {
		if ls.name != target {
			continue
		}
		text, mime, atts, err := readSessionResource(ctx, ls.name, ls.session, uri)
		if err != nil && b.pool != nil && ls.key != "" && ctx.Err() == nil {
			if isTransportError(err) {
				b.pool.evictSession(ls.key, ls.session)
			}
		}
		return text, mime, atts, err
	}
	return "", "", nil, fmt.Errorf("MCP server %q is not connected", target)
}

// Pool maintains warm, reusable MCP client sessions across runs in cobod so
// stdio/HTTP servers avoid cold-start penalties, stay synced on list_changed
// notifications, share sessions across tool/resource/prompt calls, and persist
// refreshed OAuth tokens through an optional TokenStore.
type Pool struct {
	baseCtx    context.Context
	cancelBase context.CancelFunc
	wg         sync.WaitGroup

	mu         sync.Mutex
	entries    map[string]*pooledEntry
	idleTTL    time.Duration
	tokenStore *TokenStore
	oauthMgr   *OAuthManager
	closed     bool
}

// OAuth returns a Pool-owned OAuthManager bound to the configured TokenStore (or
// fallback when none was attached yet) that evicts the server's cached sessions
// immediately after login succeeds.
func (p *Pool) OAuth(fallback *TokenStore) *OAuthManager {
	if p == nil {
		return NewOAuthManager(fallback, nil)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tokenStore == nil && fallback != nil {
		p.tokenStore = fallback
	}
	if p.oauthMgr == nil {
		p.oauthMgr = NewOAuthManager(p.tokenStore, p.EvictServer)
	}
	return p.oauthMgr
}

func NewPool(idleTTL time.Duration) *Pool {
	if idleTTL <= 0 {
		idleTTL = 10 * time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Pool{
		baseCtx:    ctx,
		cancelBase: cancel,
		entries:    make(map[string]*pooledEntry),
		idleTTL:    idleTTL,
	}
}

// SetTokenStore configures the persistent 0600 OAuth token store used to overlay
// browser PKCE credentials and persist rotating refresh tokens outside repos.
func (p *Pool) SetTokenStore(store *TokenStore) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.tokenStore = store
	p.mu.Unlock()
}

func (p *Pool) getTokenStore() *TokenStore {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	s := p.tokenStore
	p.mu.Unlock()
	return s
}

func serverKey(dir string, cfg Server) string {
	// Exclude volatile access/refresh tokens so in-place OAuth refresh does not churn sessions.
	norm := cfg
	if cfg.OAuth != nil {
		o := *cfg.OAuth
		o.AccessToken = ""
		o.RefreshToken = ""
		o.ExpiresAt = ""
		norm.OAuth = &o
	}
	sb := norm.sandboxOptions()
	sb.Sandbox = sb.EffectiveSandbox()
	sb.ModeFunc = nil
	norm.Sandbox.ModeFunc = nil
	raw, err := json.Marshal(struct {
		Dir     string                   `json:"dir"`
		Server  Server                   `json:"server"`
		Sandbox workspace.CommandOptions `json:"sandbox"`
	}{Dir: dir, Server: norm, Sandbox: sb})
	if err != nil {
		raw = []byte(fmt.Sprintf("%s|%s|%s|%v", dir, cfg.Name, sb.Sandbox, norm))
	}
	sum := sha256.Sum256(raw)
	return cfg.Name + ":" + hex.EncodeToString(sum[:8])
}

func serverRunnable(cfg Server) bool {
	if !cfg.IsEnabled() {
		return false
	}
	if cfg.EffectiveTransport() == "stdio" && strings.TrimSpace(cfg.Command) == "" {
		return false
	}
	if cfg.EffectiveTransport() == "http" && strings.TrimSpace(cfg.URL) == "" {
		return false
	}
	return true
}

func (p *Pool) acquireSessions(ctx context.Context, dir string, servers []Server, needFreshTools bool) ([]leasedSession, map[string][]agent.Tool, []string, func()) {
	var leased []leasedSession
	toolsByKey := map[string][]agent.Tool{}
	var warnings []string
	store := p.getTokenStore()

	for _, rawCfg := range servers {
		if !serverRunnable(rawCfg) {
			continue
		}
		key := serverKey(dir, rawCfg)
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			warnings = append(warnings, fmt.Sprintf("MCP %s skipped: pool closed", rawCfg.Name))
			continue
		}
		if existing, ok := p.entries[key]; ok {
			existing.refs++
			existing.lastUsed = time.Now()
			sess := existing.session
			dirty := needFreshTools && existing.dirtyTools
			tools := wrapPooledTools(p, key, sess, existing.tools)
			p.mu.Unlock()

			if dirty {
				refreshed, err := p.refreshToolsSync(ctx, key, rawCfg.Name, sess)
				if err == nil {
					tools = wrapPooledTools(p, key, sess, refreshed)
				} else {
					p.releaseKeys([]string{key})
					p.evictSession(key, sess)
					ls, freshTools, cErr := p.connectAndInsert(ctx, dir, key, rawCfg, store)
					if cErr != nil {
						warnings = append(warnings, cErr.Error())
						continue
					}
					leased = append(leased, ls)
					toolsByKey[key] = freshTools
					continue
				}
			}
			leased = append(leased, leasedSession{key: key, name: rawCfg.Name, session: sess})
			toolsByKey[key] = tools
			continue
		}
		p.mu.Unlock()

		ls, tools, err := p.connectAndInsert(ctx, dir, key, rawCfg, store)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		leased = append(leased, ls)
		toolsByKey[key] = tools
	}

	keys := make([]string, len(leased))
	for i, ls := range leased {
		keys[i] = ls.key
	}
	release := func() { p.releaseKeys(keys) }
	return leased, toolsByKey, warnings, release
}

func (p *Pool) connectAndInsert(ctx context.Context, dir string, key string, rawCfg Server, store *TokenStore) (leasedSession, []agent.Tool, error) {
	cfg := rawCfg
	var onRefresh func(OAuthConfig)
	if store != nil {
		cfg = store.Overlay(rawCfg)
		name, rawURL := rawCfg.Name, rawCfg.URL
		onRefresh = func(tok OAuthConfig) { _ = store.Save(name, rawURL, tok) }
	}

	var sessionRef atomic.Pointer[mcp.ClientSession]
	var earlyToolsDirty, earlyResDirty, earlyPromptDirty atomic.Bool
	copts := connectOptions{
		enablePush:     true,
		onTokenRefresh: onRefresh,
		onToolsChanged: func() {
			sess := sessionRef.Load()
			if sess == nil {
				earlyToolsDirty.Store(true)
				return
			}
			p.markToolsDirty(key, rawCfg.Name, sess)
		},
		onResourcesChanged: func() {
			sess := sessionRef.Load()
			if sess == nil {
				earlyResDirty.Store(true)
				return
			}
			p.markResourcesDirty(key, sess)
		},
		onPromptsChanged: func() {
			sess := sessionRef.Load()
			if sess == nil {
				earlyPromptDirty.Store(true)
				return
			}
			p.markPromptsDirty(key, sess)
		},
	}

	session, _, tools, err := connectOneWithOptions(ctx, dir, cfg, copts)
	if err != nil {
		return leasedSession{}, nil, err
	}
	sessionRef.Store(session)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = session.Close()
		return leasedSession{}, nil, fmt.Errorf("MCP %s skipped: pool closed", rawCfg.Name)
	}
	if race, ok := p.entries[key]; ok {
		race.refs++
		race.lastUsed = time.Now()
		wrapped := wrapPooledTools(p, key, race.session, race.tools)
		raceSess := race.session
		p.mu.Unlock()
		_ = session.Close()
		return leasedSession{key: key, name: rawCfg.Name, session: raceSess}, wrapped, nil
	}
	entry := &pooledEntry{
		key:            key,
		name:           rawCfg.Name,
		session:        session,
		tools:          tools,
		dirtyTools:     earlyToolsDirty.Load(),
		dirtyResources: earlyResDirty.Load(),
		dirtyPrompts:   earlyPromptDirty.Load(),
		lastUsed:       time.Now(),
		refs:           1,
	}
	p.entries[key] = entry
	needsKick := entry.dirtyTools
	wrapped := wrapPooledTools(p, key, session, tools)
	p.mu.Unlock()

	if needsKick {
		p.markToolsDirty(key, rawCfg.Name, session)
	}
	return leasedSession{key: key, name: rawCfg.Name, session: session}, wrapped, nil
}

func (p *Pool) markToolsDirty(key, serverName string, sess *mcp.ClientSession) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	e, ok := p.entries[key]
	if !ok || e.session != sess {
		p.mu.Unlock()
		return
	}
	e.toolGen++
	e.dirtyTools = true
	if e.refreshingTools {
		p.mu.Unlock()
		return
	}
	e.refreshingTools = true
	gen := e.toolGen
	p.wg.Add(1)
	p.mu.Unlock()

	go func() {
		defer p.wg.Done()
		for {
			refreshCtx, cancel := context.WithTimeout(p.baseCtx, 10*time.Second)
			_, tools, err := listSessionTools(refreshCtx, serverName, sess)
			cancel()

			p.mu.Lock()
			e, ok := p.entries[key]
			if !ok || e.session != sess || p.closed {
				if ok && e.session == sess {
					e.refreshingTools = false
				}
				p.mu.Unlock()
				return
			}
			if err != nil {
				e.refreshingTools = false
				p.mu.Unlock()
				if p.baseCtx.Err() == nil && isTransportError(err) {
					p.evictSession(key, sess)
				}
				return
			}
			e.tools = tools
			if e.toolGen != gen {
				gen = e.toolGen
				p.mu.Unlock()
				continue
			}
			e.dirtyTools = false
			e.refreshingTools = false
			p.mu.Unlock()
			return
		}
	}()
}

func (p *Pool) refreshToolsSync(ctx context.Context, key, serverName string, sess *mcp.ClientSession) ([]agent.Tool, error) {
	p.mu.Lock()
	var gen uint64
	if e, ok := p.entries[key]; ok && e.session == sess {
		gen = e.toolGen
	}
	p.mu.Unlock()
	refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, tools, err := listSessionTools(refreshCtx, serverName, sess)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if e, ok := p.entries[key]; ok && e.session == sess {
		e.tools = tools
		if e.toolGen == gen {
			e.dirtyTools = false
		}
	}
	p.mu.Unlock()
	return tools, nil
}

func (p *Pool) markResourcesDirty(key string, sess *mcp.ClientSession) {
	p.mu.Lock()
	if e, ok := p.entries[key]; ok && e.session == sess {
		e.dirtyResources = true
	}
	p.mu.Unlock()
}

func (p *Pool) markPromptsDirty(key string, sess *mcp.ClientSession) {
	p.mu.Lock()
	if e, ok := p.entries[key]; ok && e.session == sess {
		e.dirtyPrompts = true
	}
	p.mu.Unlock()
}

func (p *Pool) listEntryResources(ctx context.Context, key, serverName string, sess *mcp.ClientSession) ([]Resource, []ResourceTemplate, error) {
	p.mu.Lock()
	if e, ok := p.entries[key]; ok && e.session == sess && e.hasResourcesCache && !e.dirtyResources {
		res := append([]Resource(nil), e.resources...)
		tmpl := append([]ResourceTemplate(nil), e.templates...)
		p.mu.Unlock()
		return res, tmpl, nil
	}
	p.mu.Unlock()

	res, tmpl, err := listSessionResources(ctx, serverName, sess)
	if err != nil {
		if ctx.Err() == nil && isTransportError(err) {
			p.evictSession(key, sess)
		}
		return nil, nil, err
	}
	p.mu.Lock()
	if e, ok := p.entries[key]; ok && e.session == sess {
		e.resources = append([]Resource(nil), res...)
		e.templates = append([]ResourceTemplate(nil), tmpl...)
		e.hasResourcesCache = true
		e.dirtyResources = false
	}
	p.mu.Unlock()
	return res, tmpl, nil
}

func (p *Pool) listEntryPrompts(ctx context.Context, key, serverName string, sess *mcp.ClientSession) ([]Prompt, error) {
	p.mu.Lock()
	if e, ok := p.entries[key]; ok && e.session == sess && e.hasPromptsCache && !e.dirtyPrompts {
		out := append([]Prompt(nil), e.prompts...)
		p.mu.Unlock()
		return out, nil
	}
	p.mu.Unlock()

	prompts, err := listSessionPrompts(ctx, serverName, sess)
	if err != nil {
		if ctx.Err() == nil && isTransportError(err) {
			p.evictSession(key, sess)
		}
		return nil, err
	}
	p.mu.Lock()
	if e, ok := p.entries[key]; ok && e.session == sess {
		e.prompts = append([]Prompt(nil), prompts...)
		e.hasPromptsCache = true
		e.dirtyPrompts = false
	}
	p.mu.Unlock()
	return prompts, nil
}

// AcquireBundle connects (or reuses warm sessions) for all enabled servers,
// refreshing any entries flagged by notifications/tools/list_changed and returning
// tools plus leased resource accessors.
func (p *Pool) AcquireBundle(ctx context.Context, dir string, servers []Server) (*Bundle, []string, func()) {
	leased, toolsByKey, warnings, release := p.acquireSessions(ctx, dir, servers, true)
	b := &Bundle{pool: p, sessions: leased}
	for _, ls := range leased {
		b.Tools = append(b.Tools, toolsByKey[ls.key]...)
		if sessionSupportsResources(ls.session) {
			b.HasResources = true
		}
	}
	return b, warnings, release
}

// AcquireAll connects (or reuses warm sessions) for all enabled servers.
func (p *Pool) AcquireAll(ctx context.Context, dir string, servers []Server) ([]agent.Tool, []string, func()) {
	b, warnings, release := p.AcquireBundle(ctx, dir, servers)
	return b.Tools, warnings, release
}

// ListResources enumerates resources and templates across warm pooled sessions.
func (p *Pool) ListResources(ctx context.Context, dir string, servers []Server, serverFilter string) ResourceList {
	filtered := filterServersByName(servers, serverFilter)
	leased, _, warnings, release := p.acquireSessions(ctx, dir, filtered, false)
	defer release()
	b := &Bundle{pool: p, sessions: leased}
	out := b.ListResources(ctx, serverFilter)
	out.Warnings = append(warnings, out.Warnings...)
	return out
}

// ReadResource reads uri from serverName via the warm pooled session.
func (p *Pool) ReadResource(ctx context.Context, dir string, servers []Server, serverName, uri string) (string, string, []agent.Attachment, error) {
	filtered := filterServersByName(servers, serverName)
	if len(filtered) == 0 {
		return "", "", nil, fmt.Errorf("MCP server %q not found or disabled", serverName)
	}
	leased, _, warnings, release := p.acquireSessions(ctx, dir, filtered, false)
	defer release()
	if len(leased) == 0 {
		if len(warnings) > 0 {
			return "", "", nil, fmt.Errorf("%s", strings.Join(warnings, "; "))
		}
		return "", "", nil, fmt.Errorf("MCP server %q is unavailable", serverName)
	}
	b := &Bundle{pool: p, sessions: leased}
	return b.ReadResource(ctx, serverName, uri)
}

// ListPrompts enumerates prompts across warm pooled sessions.
func (p *Pool) ListPrompts(ctx context.Context, dir string, servers []Server, serverFilter string) PromptList {
	filtered := filterServersByName(servers, serverFilter)
	leased, _, warnings, release := p.acquireSessions(ctx, dir, filtered, false)
	defer release()
	out := PromptList{Warnings: warnings}
	for _, ls := range leased {
		if !sessionSupportsPrompts(ls.session) {
			continue
		}
		items, err := p.listEntryPrompts(ctx, ls.key, ls.name, ls.session)
		if err != nil {
			out.Warnings = append(out.Warnings, err.Error())
			continue
		}
		out.Prompts = append(out.Prompts, items...)
	}
	sort.Slice(out.Prompts, func(i, j int) bool {
		if out.Prompts[i].Server != out.Prompts[j].Server {
			return out.Prompts[i].Server < out.Prompts[j].Server
		}
		return out.Prompts[i].Name < out.Prompts[j].Name
	})
	return out
}

// GetPrompt fetches and renders promptName from serverName via the warm pooled session.
func (p *Pool) GetPrompt(ctx context.Context, dir string, servers []Server, serverName, promptName string, args map[string]string, rawArgs string) (ExpandedPrompt, error) {
	filtered := filterServersByName(servers, serverName)
	if len(filtered) == 0 {
		return ExpandedPrompt{}, fmt.Errorf("MCP server %q not found or disabled", serverName)
	}
	leased, _, warnings, release := p.acquireSessions(ctx, dir, filtered, false)
	defer release()
	if len(leased) == 0 {
		if len(warnings) > 0 {
			return ExpandedPrompt{}, fmt.Errorf("%s", strings.Join(warnings, "; "))
		}
		return ExpandedPrompt{}, fmt.Errorf("MCP server %q is unavailable", serverName)
	}
	ls := leased[0]
	resolvedArgs := args
	if len(resolvedArgs) == 0 && strings.TrimSpace(rawArgs) != "" || resolvedArgs == nil {
		prompts, _ := p.listEntryPrompts(ctx, ls.key, ls.name, ls.session)
		var declared []PromptArgument
		for _, pr := range prompts {
			if pr.Name == promptName {
				declared = pr.Arguments
				break
			}
		}
		if len(resolvedArgs) == 0 {
			parsed, err := ParsePromptArgs(rawArgs, declared)
			if err != nil {
				return ExpandedPrompt{}, err
			}
			resolvedArgs = parsed
		}
	}
	exp, err := getSessionPrompt(ctx, ls.name, ls.session, promptName, resolvedArgs)
	if err != nil && ctx.Err() == nil && isTransportError(err) {
		p.evictSession(ls.key, ls.session)
	}
	return exp, err
}

func filterServersByName(servers []Server, name string) []Server {
	target := strings.TrimSpace(name)
	if target == "" {
		return servers
	}
	var out []Server
	for _, s := range servers {
		if s.Name == target {
			out = append(out, s)
		}
	}
	return out
}

func (p *Pool) releaseKeys(keys []string) {
	p.mu.Lock()
	now := time.Now()
	for _, k := range keys {
		if e, ok := p.entries[k]; ok {
			if e.refs > 0 {
				e.refs--
			}
			e.lastUsed = now
		}
	}
	var evict []*mcp.ClientSession
	for k, e := range p.entries {
		if e.refs == 0 && now.Sub(e.lastUsed) > p.idleTTL {
			evict = append(evict, e.session)
			delete(p.entries, k)
		}
	}
	p.mu.Unlock()
	for _, s := range evict {
		if s != nil {
			_ = s.Close()
		}
	}
}

func (p *Pool) evictSession(key string, target *mcp.ClientSession) {
	p.mu.Lock()
	e, ok := p.entries[key]
	if ok && (target == nil || e.session == target) {
		delete(p.entries, key)
	} else {
		ok = false
	}
	p.mu.Unlock()
	if ok && e.session != nil {
		_ = e.session.Close()
	}
}

// EvictServer closes and removes every pooled session registered under server name
// (used after completing OAuth login/logout so the next call connects with fresh credentials).
func (p *Pool) EvictServer(name string) {
	if p == nil {
		return
	}
	target := strings.TrimSpace(name)
	if target == "" {
		return
	}
	p.mu.Lock()
	var sessions []*mcp.ClientSession
	for k, e := range p.entries {
		if e.name == target {
			if e.session != nil {
				sessions = append(sessions, e.session)
			}
			delete(p.entries, k)
		}
	}
	p.mu.Unlock()
	for _, s := range sessions {
		_ = s.Close()
	}
}

func isTransportError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return !strings.Contains(msg, "MCP tool reported an error") &&
		!strings.Contains(msg, "invalid params") &&
		!strings.Contains(msg, "method not found") &&
		!strings.Contains(msg, "not found")
}

func wrapPooledTools(p *Pool, key string, sess *mcp.ClientSession, raw []agent.Tool) []agent.Tool {
	out := make([]agent.Tool, len(raw))
	for i, t := range raw {
		inner := t
		out[i] = remoteTool{
			spec: inner.Spec(),
			run: func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
				res, err := inner.Run(ctx, inv)
				if err != nil && ctx.Err() == nil && isTransportError(err) {
					p.evictSession(key, sess)
				}
				return res, err
			},
		}
	}
	return out
}

// ConnectBundleBestEffort connects without pooling, degrading individual server
// failures into warnings and returning tools plus leased resource accessors.
func ConnectBundleBestEffort(ctx context.Context, dir string, servers []Server, store *TokenStore) (*Bundle, []string, func()) {
	b := &Bundle{}
	var warnings []string
	var closers []func()
	for _, rawCfg := range servers {
		if !serverRunnable(rawCfg) {
			continue
		}
		cfg := rawCfg
		var onRefresh func(OAuthConfig)
		if store != nil {
			cfg = store.Overlay(rawCfg)
			name, rawURL := rawCfg.Name, rawCfg.URL
			onRefresh = func(tok OAuthConfig) { _ = store.Save(name, rawURL, tok) }
		}
		session, _, tools, err := connectOneWithOptions(ctx, dir, cfg, connectOptions{onTokenRefresh: onRefresh})
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		s := session
		closers = append(closers, func() { _ = s.Close() })
		b.Tools = append(b.Tools, tools...)
		b.sessions = append(b.sessions, leasedSession{name: rawCfg.Name, session: session})
		if sessionSupportsResources(session) {
			b.HasResources = true
		}
	}
	cleanup := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}
	return b, warnings, cleanup
}

// ConnectAllBestEffort connects without pooling, degrading individual server failures to warnings.
func ConnectAllBestEffort(ctx context.Context, dir string, servers []Server) ([]agent.Tool, []string, func()) {
	b, warnings, cleanup := ConnectBundleBestEffort(ctx, dir, servers, nil)
	return b.Tools, warnings, cleanup
}

// ResetIdle closes and evicts pooled MCP client sessions that are not currently
// leased by an active run, so /reload picks up fresh server code/configuration.
func (p *Pool) ResetIdle() {
	if p == nil {
		return
	}
	p.mu.Lock()
	var sessions []*mcp.ClientSession
	for k, e := range p.entries {
		if e.refs == 0 {
			if e.session != nil {
				sessions = append(sessions, e.session)
			}
			delete(p.entries, k)
		}
	}
	p.mu.Unlock()
	for _, s := range sessions {
		_ = s.Close()
	}
}

// Close terminates all pooled MCP client sessions and waits for active refresh workers.
func (p *Pool) Close() {
	if p == nil {
		return
	}
	if p.cancelBase != nil {
		p.cancelBase()
	}
	p.mu.Lock()
	p.closed = true
	sessions := make([]*mcp.ClientSession, 0, len(p.entries))
	for k, e := range p.entries {
		if e.session != nil {
			sessions = append(sessions, e.session)
		}
		delete(p.entries, k)
	}
	oauthMgr := p.oauthMgr
	p.oauthMgr = nil
	p.mu.Unlock()
	if oauthMgr != nil {
		oauthMgr.Close()
	}
	for _, s := range sessions {
		_ = s.Close()
	}
	p.wg.Wait()
}
