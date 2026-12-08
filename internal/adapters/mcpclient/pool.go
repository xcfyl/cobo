package mcpclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"cobo.local/agent/internal/agent"
)

type pooledEntry struct {
	key      string
	session  interface{ Close() error }
	tools    []agent.Tool
	lastUsed time.Time
	refs     int
}

// Pool maintains warm, reusable MCP client sessions across runs in cobod so
// stdio/HTTP servers avoid cold-start penalties and keep session state alive.
type Pool struct {
	mu      sync.Mutex
	entries map[string]*pooledEntry
	idleTTL time.Duration
	closed  bool
}

func NewPool(idleTTL time.Duration) *Pool {
	if idleTTL <= 0 {
		idleTTL = 10 * time.Minute
	}
	return &Pool{
		entries: make(map[string]*pooledEntry),
		idleTTL: idleTTL,
	}
}

func serverKey(dir string, cfg Server) string {
	raw, _ := json.Marshal(struct {
		Dir    string `json:"dir"`
		Server Server `json:"server"`
	}{Dir: dir, Server: cfg})
	sum := sha256.Sum256(raw)
	return cfg.Name + ":" + hex.EncodeToString(sum[:8])
}

// AcquireAll connects (or reuses warm sessions) for all enabled servers.
// Individual server connection failures degrade gracefully into warnings
// instead of aborting the whole run.
func (p *Pool) AcquireAll(ctx context.Context, dir string, env []string, servers []Server) ([]agent.Tool, []string, func()) {
	var allTools []agent.Tool
	var warnings []string
	var acquiredKeys []string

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
		key := serverKey(dir, cfg)
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			warnings = append(warnings, fmt.Sprintf("MCP %s skipped: pool closed", cfg.Name))
			continue
		}
		if existing, ok := p.entries[key]; ok {
			existing.refs++
			existing.lastUsed = time.Now()
			tools := wrapPooledTools(p, key, existing.tools)
			p.mu.Unlock()
			acquiredKeys = append(acquiredKeys, key)
			allTools = append(allTools, tools...)
			continue
		}
		p.mu.Unlock()

		session, _, tools, err := connectOne(ctx, dir, env, cfg)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}

		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = session.Close()
			continue
		}
		if race, ok := p.entries[key]; ok {
			race.refs++
			race.lastUsed = time.Now()
			wrapped := wrapPooledTools(p, key, race.tools)
			p.mu.Unlock()
			_ = session.Close()
			acquiredKeys = append(acquiredKeys, key)
			allTools = append(allTools, wrapped...)
			continue
		}
		p.entries[key] = &pooledEntry{
			key:      key,
			session:  session,
			tools:    tools,
			lastUsed: time.Now(),
			refs:     1,
		}
		wrapped := wrapPooledTools(p, key, tools)
		p.mu.Unlock()
		acquiredKeys = append(acquiredKeys, key)
		allTools = append(allTools, wrapped...)
	}

	release := func() {
		p.mu.Lock()
		now := time.Now()
		for _, k := range acquiredKeys {
			if e, ok := p.entries[k]; ok {
				if e.refs > 0 {
					e.refs--
				}
				e.lastUsed = now
			}
		}
		var evict []interface{ Close() error }
		for k, e := range p.entries {
			if e.refs == 0 && now.Sub(e.lastUsed) > p.idleTTL {
				evict = append(evict, e.session)
				delete(p.entries, k)
			}
		}
		p.mu.Unlock()
		for _, s := range evict {
			_ = s.Close()
		}
	}
	return allTools, warnings, release
}

func (p *Pool) evict(key string) {
	p.mu.Lock()
	e, ok := p.entries[key]
	if ok {
		delete(p.entries, key)
	}
	p.mu.Unlock()
	if ok && e.session != nil {
		_ = e.session.Close()
	}
}

func wrapPooledTools(p *Pool, key string, raw []agent.Tool) []agent.Tool {
	out := make([]agent.Tool, len(raw))
	for i, t := range raw {
		inner := t
		out[i] = remoteTool{
			spec: inner.Spec(),
			run: func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
				res, err := inner.Run(ctx, inv)
				if err != nil && ctx.Err() == nil && !strings.Contains(err.Error(), "MCP tool reported an error") {
					// Evict broken transport so the next run reconnects cleanly.
					p.evict(key)
				}
				return res, err
			},
		}
	}
	return out
}

// ConnectAllBestEffort connects without pooling, degrading individual server failures to warnings.
func ConnectAllBestEffort(ctx context.Context, dir string, env []string, servers []Server) ([]agent.Tool, []string, func()) {
	var allTools []agent.Tool
	var warnings []string
	var closers []func()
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
		tools, closeOne, err := Connect(ctx, dir, env, cfg)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		if closeOne != nil {
			closers = append(closers, closeOne)
		}
		allTools = append(allTools, tools...)
	}
	cleanup := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}
	return allTools, warnings, cleanup
}

// ResetIdle closes and evicts pooled MCP client sessions that are not currently
// leased by an active run, so /reload picks up fresh server code/configuration.
func (p *Pool) ResetIdle() {
	if p == nil {
		return
	}
	p.mu.Lock()
	var sessions []interface{ Close() error }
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

// Close terminates all pooled MCP client sessions.
func (p *Pool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	sessions := make([]interface{ Close() error }, 0, len(p.entries))
	for k, e := range p.entries {
		if e.session != nil {
			sessions = append(sessions, e.session)
		}
		delete(p.entries, k)
	}
	p.mu.Unlock()
	for _, s := range sessions {
		_ = s.Close()
	}
}
