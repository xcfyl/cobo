package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cobo.local/agent/internal/agent"
)

type Service struct {
	store       Store
	models      ModelFactory
	credentials Credentials
	tools       ToolFactory
	wake        chan struct{}

	gate   sync.Mutex
	active string
	cancel context.CancelFunc

	progress       sync.RWMutex
	partial        Partial
	partialSession string
}

func New(store Store, models ModelFactory, credentials Credentials, tools ToolFactory) *Service {
	return &Service{store: store, models: models, credentials: credentials, tools: tools, wake: make(chan struct{}, 1)}
}

type InputError string

func (e InputError) Error() string { return string(e) }
func invalid(text string) error    { return InputError(text) }

func (s *Service) Sessions() ([]Session, error) { return s.store.Sessions() }
func (s *Service) NewSession(dir, title, profile string) (Session, error) {
	if strings.TrimSpace(dir) == "" {
		return Session{}, invalid("enter the workspace directory")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return Session{}, invalid("invalid workspace directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return Session{}, invalid("workspace directory does not exist")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return Session{}, invalid("workspace must be a directory")
	}
	if profile == "" {
		profile, err = s.store.Setting("defaultProfile")
		if err != nil {
			return Session{}, err
		}
	}
	if profile != "" {
		if _, err := s.store.Profile(profile); err != nil {
			return Session{}, err
		}
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = filepath.Base(root)
	}
	session := Session{ID: agent.ID(), Title: title, Workspace: root, ProfileID: profile}
	if err := s.store.Create(session); err != nil {
		return Session{}, err
	}
	return s.store.Session(session.ID)
}
func (s *Service) SelectProfile(session, id string) error {
	if _, err := s.store.Profile(id); err != nil {
		return err
	}
	return s.store.SelectProfile(session, id)
}
func (s *Service) Snapshot(id string) (Snapshot, error) {
	s.progress.RLock()
	defer s.progress.RUnlock()
	snap, err := s.store.Snapshot(id)
	if err == nil && s.partialSession == id {
		snap.Partial = s.partial
	}
	return snap, err
}
func (s *Service) Events(id string, after int64) ([]Event, error) { return s.store.Events(id, after) }
func (s *Service) ToolLog(sessionID, callID string) (ToolLog, error) {
	return s.store.ToolLog(sessionID, callID)
}
func (s *Service) CheckSession(id string) error {
	_, err := s.store.Session(id)
	return err
}
func (s *Service) Partial(session string) Partial {
	s.progress.RLock()
	defer s.progress.RUnlock()
	if s.partialSession != session {
		return Partial{Revision: s.partial.Revision}
	}
	return s.partial
}
func (s *Service) Submit(id, submission, input string) (Run, error) {
	input = strings.TrimSpace(input)
	if input == "" || len(input) > 100000 || submission == "" || len(submission) > 128 {
		return Run{}, invalid("provide a non-empty task and submission ID")
	}
	entry, err := s.store.Session(id)
	if err != nil {
		return Run{}, err
	}
	profile := entry.ProfileID
	if profile == "" {
		profile, err = s.store.Setting("defaultProfile")
		if err != nil {
			return Run{}, err
		}
	}
	if profile == "" {
		return Run{}, invalid("configure a model provider first")
	}
	p, err := s.store.Profile(profile)
	if err != nil {
		return Run{}, err
	}
	r, err := s.store.Submit(id, submission, input, p)
	if err == nil {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	return r, err
}
func (s *Service) Cancel(id string) error {
	s.gate.Lock()
	defer s.gate.Unlock()
	if s.active == id {
		s.cancel()
		return nil
	}
	_, err := s.store.CancelQueued(id)
	return err
}
func (s *Service) Diff(ctx context.Context, id string) (string, error) {
	entry, err := s.store.Session(id)
	if err != nil {
		return "", err
	}
	return s.tools.Diff(ctx, entry.Workspace)
}

func (s *Service) Worker(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		s.gate.Lock()
		job, err := s.store.Claim()
		var runCtx context.Context
		if err == nil {
			runCtx, s.cancel = context.WithCancel(ctx)
			s.active = job.ID
		}
		s.gate.Unlock()
		if err == nil {
			runErr := s.execute(runCtx, job)
			s.gate.Lock()
			state, detail := "completed", ""
			switch {
			case ctx.Err() != nil:
				state, detail = "interrupted", "Backend stopped during the run. Inspect the workspace before repeating a change."
			case runCtx.Err() != nil:
				state = "cancelled"
			case runErr != nil:
				state, detail = "failed", runErr.Error()
			}
			s.cancel()
			s.active = ""
			s.gate.Unlock()
			s.progress.Lock()
			s.partial = Partial{Revision: s.partial.Revision + 1}
			if err := s.store.Finish(job.Run, state, detail); err != nil {
				slog.Error("finalize run", "run", job.ID, "error", err)
			}
			s.progress.Unlock()
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			slog.Error("claim run", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
	}
}

func (s *Service) execute(ctx context.Context, j Job) error {
	var secret string
	if j.Profile.HasKey {
		var err error
		secret, err = s.credentials.Get(j.Profile.Credential)
		if err != nil || secret == "" {
			return errors.New("provider credential unavailable; check the provider settings")
		}
	}
	model, err := s.models.New(j.Profile, secret)
	if err != nil {
		return err
	}
	mcp, err := s.MCP()
	if err != nil {
		return err
	}
	tools, instructions, cleanup, err := s.tools.Build(ctx, j.Workspace, mcp)
	if err != nil {
		return err
	}
	defer cleanup()
	entries, cp, err := s.store.Context(j.SessionID)
	if err != nil {
		return err
	}
	entries = completeHistory(entries)
	config := agent.Config{Window: j.Profile.Context, Output: j.Profile.Output, Rounds: 24, Instructions: instructions}
	return agent.Run(ctx, model, tools, journal{s, j.Run}, config, entries, cp)
}

// Providers require every past tool call to have a paired result. A call
// interrupted by a crash receives a synthetic result for model context only.
func completeHistory(entries []agent.Entry) []agent.Entry {
	out := make([]agent.Entry, 0, len(entries))
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		out = append(out, e)
		if len(e.Calls) == 0 {
			continue
		}
		results := map[string]agent.Entry{}
		for i+1 < len(entries) && entries[i+1].Role == "tool" {
			i++
			results[entries[i].CallID] = entries[i]
		}
		for _, c := range e.Calls {
			result, ok := results[c.ID]
			if !ok {
				result = agent.Entry{Seq: e.Seq, Message: agent.Message{Role: "tool", CallID: c.ID, Failed: true, Text: "Previous run stopped before a result was recorded. Execution outcome is unknown. Inspect state before repeating."}}
			}
			out = append(out, result)
		}
	}
	return out
}

type journal struct {
	s *Service
	r Run
}

func (j journal) Message(m agent.Message) (int64, error) {
	j.s.progress.Lock()
	defer j.s.progress.Unlock()
	n, err := j.s.store.Append(j.r, m)
	if err == nil {
		j.s.partial = Partial{Revision: j.s.partial.Revision + 1}
	}
	return n, err
}
func (j journal) Start(c agent.Call) error { return j.s.store.Start(j.r, c) }
func (j journal) Output(c agent.Call, chunks []agent.OutputChunk, truncated bool) error {
	return j.s.store.Output(j.r, ToolOutput{CallID: c.ID, Chunks: chunks, Truncated: truncated})
}
func (j journal) Result(c agent.Call, m agent.Message, execution *agent.Execution) (int64, error) {
	return j.s.store.Result(j.r, c, m, execution)
}
func (j journal) Compact(cp agent.Checkpoint) error { return j.s.store.Compact(j.r, cp) }
func (j journal) Delta(delta string) {
	j.s.progress.Lock()
	defer j.s.progress.Unlock()
	p := &j.s.partial
	if len(p.Text)+len(delta) > 128000 {
		return
	}
	j.s.partialSession = j.r.SessionID
	p.RunID = j.r.ID
	p.Revision++
	p.Text += delta
}

func (s *Service) Profiles() ([]Profile, string, error) {
	items, err := s.store.Profiles()
	if err != nil {
		return nil, "", err
	}
	id, err := s.store.Setting("defaultProfile")
	return items, id, err
}
func (s *Service) Default(id string) error {
	if _, err := s.store.Profile(id); err != nil {
		return err
	}
	return s.store.SetSetting("defaultProfile", id)
}

func normalize(p Profile, needModel bool) (Profile, error) {
	p.Name, p.Model, p.URL = strings.TrimSpace(p.Name), strings.TrimSpace(p.Model), strings.TrimRight(strings.TrimSpace(p.URL), "/")
	if p.Protocol != "chat-completions" && p.Protocol != "anthropic" {
		return p, invalid("select a supported model protocol")
	}
	base, err := url.Parse(p.URL)
	if err != nil || base.Hostname() == "" || (base.Scheme != "https" && base.Scheme != "http") || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return p, invalid("enter an HTTP(S) base URL without credentials, query or fragment")
	}
	if needModel && (p.Name == "" || p.Model == "") {
		return p, invalid("provide a provider name and model ID")
	}
	if p.Context == 0 {
		p.Context = 32768
	}
	if p.Output == 0 {
		p.Output = 2048
	}
	if p.Context < 4096 || p.Context > 4000000 || p.Output < 128 || p.Output > p.Context-2048 {
		return p, invalid("invalid context or output token budget")
	}
	return p, nil
}

func (s *Service) profileInput(p Profile, key string, clear, resolve bool) (Profile, string, error) {
	p.Credential, p.HasKey = "", false
	if p.ID != "" {
		old, err := s.store.Profile(p.ID)
		if err != nil {
			return p, "", err
		}
		if old.Protocol == p.Protocol && old.URL == p.URL && !clear {
			p.Credential, p.HasKey = old.Credential, old.HasKey
			if key == "" && p.HasKey && resolve {
				key, err = s.credentials.Get(p.Credential)
				if err != nil {
					return p, "", fmt.Errorf("read provider credential: %w", err)
				}
			}
		}
	}
	if clear {
		key = ""
	}
	return p, key, nil
}
func (s *Service) SaveProfile(p Profile, key string, clear bool) (Profile, error) {
	p, err := normalize(p, true)
	if err != nil {
		return p, err
	}
	p, key, err = s.profileInput(p, key, clear, false)
	if err != nil {
		return p, err
	}
	if p.ID == "" {
		p.ID = agent.ID()
	}
	if key != "" {
		// A fresh reference allows queued runs to use the credentials they captured.
		ref := agent.ID()
		if err := s.credentials.Set(ref, key); err != nil {
			return p, fmt.Errorf("save provider credential: %w", err)
		}
		p.HasKey, p.Credential = true, ref
	}
	err = s.store.SaveProfile(p)
	return p, err
}
func (s *Service) Models(ctx context.Context, p Profile, key string, clear bool) ([]string, error) {
	p, err := normalize(p, false)
	if err != nil {
		return nil, err
	}
	p, key, err = s.profileInput(p, key, clear, true)
	if err != nil {
		return nil, err
	}
	return s.models.List(ctx, p, key)
}

type Probe struct {
	Text      bool   `json:"text"`
	Streaming bool   `json:"streaming"`
	Tools     bool   `json:"tools"`
	Detail    string `json:"detail,omitempty"`
}

func (s *Service) Probe(ctx context.Context, p Profile, key string, clear bool) (Probe, error) {
	var result Probe
	p, err := normalize(p, true)
	if err != nil {
		return result, err
	}
	p, key, err = s.profileInput(p, key, clear, true)
	if err != nil {
		return result, err
	}
	m, err := s.models.New(p, key)
	if err != nil {
		return result, err
	}
	reply, err := m.Generate(ctx, "Reply with the word OK.", []agent.Message{{Role: "user", Text: "Reply OK."}}, nil, func(delta string) { result.Streaming = result.Streaming || delta != "" })
	if err != nil {
		return result, err
	}
	result.Text = strings.TrimSpace(reply.Text) != ""
	specs := []agent.Spec{{Name: "connection_test", Description: "A no-op for verifying tool calls.", Schema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}}
	reply, err = m.Generate(ctx, "Call connection_test with an empty object.", []agent.Message{{Role: "user", Text: "Call connection_test now."}}, specs, nil)
	if err != nil {
		result.Detail = err.Error()
		return result, nil
	}
	for _, c := range reply.Calls {
		result.Tools = result.Tools || c.Name == "connection_test" && json.Valid(c.Args)
	}
	return result, nil
}
func (s *Service) MCP() (MCPConfig, error) {
	var config MCPConfig
	raw, err := s.store.Setting("mcp")
	if err != nil || raw == "" {
		return config, err
	}
	return config, json.Unmarshal([]byte(raw), &config)
}
func (s *Service) SaveMCP(cfg MCPConfig) error {
	cfg.Name, cfg.Command = strings.TrimSpace(cfg.Name), strings.TrimSpace(cfg.Command)
	if cfg.Command != "" && cfg.Name == "" {
		return invalid("give the MCP server a name")
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.store.SetSetting("mcp", string(data))
}
