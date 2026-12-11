package httpapi

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/protocol"
)

type server struct{ s *app.Service }

// Options carries daemon runtime metadata and lifecycle hooks surfaced by
// GET /v1/daemon/health and POST /v1/daemon/shutdown.
type Options struct {
	Version   string
	Commit    string
	Date      string
	PID       int
	StartedAt string
	Binary    string
	Shutdown  func()
}

// HealthResponse describes live cobod readiness and process metadata.
type HealthResponse struct {
	Ready      bool   `json:"ready"`
	Version    string `json:"version,omitempty"`
	Commit     string `json:"commit,omitempty"`
	PID        int    `json:"pid,omitempty"`
	StartedAt  string `json:"startedAt,omitempty"`
	Binary     string `json:"binary,omitempty"`
	ActiveRuns int    `json:"activeRuns"`
}

// RouteSpec pairs an HTTP method and pattern registered on cobod's ServeMux.
type RouteSpec struct {
	Method string
	Path   string
}

// RegisteredRoutes returns the canonical list of HTTP routes served by NewWithOptions
// (used by tests to enforce 100% parity with protocol/openapi.json).
func RegisteredRoutes() []RouteSpec {
	var routes []RouteSpec
	registerRoutes(server{}, Options{}, func(pattern string, _ func(http.ResponseWriter, *http.Request)) {
		method, path, ok := splitRoutePattern(pattern)
		if ok {
			routes = append(routes, RouteSpec{Method: method, Path: path})
		}
	})
	return routes
}

func splitRoutePattern(pattern string) (string, string, bool) {
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == ' ' {
			return pattern[:i], pattern[i+1:], true
		}
	}
	return "", "", false
}

func New(s *app.Service, token string) http.Handler {
	return NewWithOptions(s, token, Options{})
}

func NewWithOptions(s *app.Service, token string, opts Options) http.Handler {
	api := server{s}
	mux := http.NewServeMux()
	registerRoutes(api, opts, mux.HandleFunc)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			send(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		protocol.SetHeaders(w.Header(), opts.Version)
		mux.ServeHTTP(w, r)
	})
}

func registerRoutes(api server, opts Options, handle func(string, func(http.ResponseWriter, *http.Request))) {
	s := api.s
	// Daemon & Diagnostics
	handle("GET /v1/daemon/health", func(w http.ResponseWriter, _ *http.Request) {
		send(w, http.StatusOK, HealthResponse{
			Ready:      true,
			Version:    opts.Version,
			Commit:     opts.Commit,
			PID:        opts.PID,
			StartedAt:  opts.StartedAt,
			Binary:     opts.Binary,
			ActiveRuns: s.ActiveRunCount(),
		})
	})
	handle("POST /v1/daemon/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if opts.Shutdown == nil {
			send(w, http.StatusNotImplemented, map[string]string{"error": "daemon shutdown is not enabled"})
			return
		}
		force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
		if !force && r.Body != nil {
			var req struct {
				Force bool `json:"force"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
			force = req.Force
		}
		if active := s.ActiveRunCount(); active > 0 && !force {
			send(w, http.StatusConflict, map[string]any{
				"error":      fmt.Sprintf("cannot stop cobod while %d run(s) are active (pass force=true to override)", active),
				"activeRuns": active,
			})
			return
		}
		send(w, http.StatusOK, map[string]any{"stopping": true, "pid": opts.PID})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		go func() {
			time.Sleep(25 * time.Millisecond)
			opts.Shutdown()
		}()
	})
	handle("GET /v1/doctor", func(w http.ResponseWriter, r *http.Request) {
		rep, err := s.Doctor(r.Context(), r.URL.Query().Get("workspace"), r.URL.Query().Get("session"))
		respond(w, rep, err)
	})
	handle("POST /v1/reload", api.reload)

	// Sessions & Timeline
	handle("GET /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		items, err := s.Sessions(app.SessionListFilter{
			Query:    r.URL.Query().Get("q"),
			Archived: r.URL.Query().Get("archived"),
		})
		respond(w, items, err)
	})
	handle("POST /v1/sessions", api.create)
	handle("GET /v1/sessions/{session}", func(w http.ResponseWriter, r *http.Request) {
		snap, err := s.Snapshot(r.PathValue("session"))
		respond(w, snap, err)
	})
	handle("PATCH /v1/sessions/{session}", api.updateSession)
	handle("GET /v1/sessions/{session}/events", api.events)
	handle("GET /v1/sessions/{session}/files", api.sessionFiles)
	handle("GET /v1/sessions/{session}/diff", func(w http.ResponseWriter, r *http.Request) {
		diff, err := s.Diff(r.Context(), r.PathValue("session"))
		respond(w, map[string]string{"diff": diff}, err)
	})
	handle("GET /v1/sessions/{session}/context", func(w http.ResponseWriter, r *http.Request) {
		bd, err := s.ContextBreakdown(r.Context(), r.PathValue("session"))
		respond(w, bd, err)
	})
	handle("POST /v1/sessions/{session}/clear", func(w http.ResponseWriter, r *http.Request) {
		res, err := s.ClearSession(r.PathValue("session"))
		respond(w, res, err)
	})
	handle("POST /v1/sessions/{session}/compact", api.compact)
	handle("POST /v1/sessions/{session}/fork", api.fork)
	handle("GET /v1/sessions/{session}/rewind", func(w http.ResponseWriter, r *http.Request) {
		status, err := s.RewindStatus(r.Context(), r.PathValue("session"))
		respond(w, status, err)
	})
	handle("POST /v1/sessions/{session}/rewind", api.rewind)
	handle("POST /v1/sessions/{session}/btw", api.askSideQuestion)
	handle("POST /v1/sessions/{session}/worktree/merge", api.mergeWorktree)
	handle("DELETE /v1/sessions/{session}/worktree", api.cleanupWorktree)

	// Session Execution Controls
	handle("PUT /v1/sessions/{session}/model", api.selectModel)
	handle("PUT /v1/sessions/{session}/permission", api.selectPermission)
	handle("PUT /v1/sessions/{session}/effort", api.selectEffort)
	handle("PUT /v1/sessions/{session}/goal", api.setGoal)
	handle("DELETE /v1/sessions/{session}/goal", func(w http.ResponseWriter, r *http.Request) {
		sess, err := s.ClearGoal(r.PathValue("session"))
		respond(w, sess, err)
	})

	// Runs, Tools, Approvals & Agents
	handle("POST /v1/sessions/{session}/runs", api.submit)
	handle("POST /v1/runs/{run}/cancel", func(w http.ResponseWriter, r *http.Request) {
		respond(w, map[string]bool{"ok": true}, s.Cancel(r.PathValue("run")))
	})
	handle("POST /v1/runs/{run}/inputs", api.addInput)
	handle("DELETE /v1/runs/{run}/inputs/{input}", api.withdrawInput)
	handle("POST /v1/approvals/{id}", api.answerApproval)
	handle("GET /v1/sessions/{session}/tools/{call}/output", func(w http.ResponseWriter, r *http.Request) {
		log, err := s.ToolLog(r.PathValue("session"), r.PathValue("call"))
		respond(w, log, err)
	})
	handle("GET /v1/sessions/{session}/agents/{agent}", func(w http.ResponseWriter, r *http.Request) {
		snap, err := s.AgentSnapshot(r.PathValue("session"), r.PathValue("agent"))
		respond(w, snap, err)
	})
	handle("GET /v1/sessions/{session}/agents/{agent}/events", api.agentEvents)
	handle("POST /v1/sessions/{session}/agents/{agent}/inputs", api.addAgentInput)
	handle("GET /v1/agents/roles", func(w http.ResponseWriter, r *http.Request) {
		roles, err := s.AgentRoles(r.URL.Query().Get("workspace"), r.URL.Query().Get("session"))
		respond(w, roles, err)
	})

	// Providers
	handle("GET /v1/providers", func(w http.ResponseWriter, _ *http.Request) {
		items, id, err := s.Profiles()
		respond(w, map[string]any{"profiles": items, "defaultId": id}, err)
	})
	handle("PUT /v1/providers", api.save)
	handle("PUT /v1/providers/default", api.setDefault)
	handle("POST /v1/providers/models", api.models)
	handle("POST /v1/providers/probe", api.probe)

	// Memory, Skills, MCP, Extensions & Triggers
	handle("GET /v1/memory", func(w http.ResponseWriter, r *http.Request) {
		ov, err := s.MemoryOverview(r.URL.Query().Get("workspace"), r.URL.Query().Get("session"))
		respond(w, ov, err)
	})
	handle("POST /v1/memory", func(w http.ResponseWriter, r *http.Request) {
		var in app.MemorySaveInput
		if parse(w, r, &in) {
			entry, err := s.SaveMemoryEntry(in)
			respond(w, entry, err)
		}
	})
	handle("GET /v1/skills", func(w http.ResponseWriter, r *http.Request) {
		items, err := s.Skills(r.URL.Query().Get("workspace"), r.URL.Query().Get("session"))
		respond(w, items, err)
	})
	handle("POST /v1/skills/expand", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Workspace string `json:"workspace"`
			SessionID string `json:"sessionId"`
			Name      string `json:"name"`
			Args      string `json:"args"`
		}
		if parse(w, r, &req) {
			exp, err := s.ExpandSkill(req.Workspace, req.SessionID, req.Name, req.Args)
			respond(w, exp, err)
		}
	})
	handle("GET /v1/mcp/servers", func(w http.ResponseWriter, r *http.Request) {
		items, err := s.EffectiveMCP(r.URL.Query().Get("workspace"), r.URL.Query().Get("session"))
		respond(w, items, err)
	})
	handle("PUT /v1/mcp/servers", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Servers []app.MCPServer `json:"servers"`
		}
		if parse(w, r, &req) {
			respond(w, map[string]bool{"ok": true}, s.SaveMCPServers(req.Servers))
		}
	})
	handle("PATCH /v1/mcp/servers/{name}", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if parse(w, r, &req) {
			srv, err := s.UpdateMCPServer(r.PathValue("name"), req.Enabled)
			respond(w, srv, err)
		}
	})
	handle("GET /v1/mcp/health", func(w http.ResponseWriter, r *http.Request) {
		statuses, err := s.MCPHealth(r.Context(), r.URL.Query().Get("workspace"), r.URL.Query().Get("session"))
		respond(w, statuses, err)
	})
	handle("GET /v1/mcp/resources", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		list, err := s.MCPResources(r.Context(), q.Get("workspace"), q.Get("session"), q.Get("server"))
		respond(w, list, err)
	})
	handle("POST /v1/mcp/resources/read", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Workspace string `json:"workspace"`
			SessionID string `json:"sessionId"`
			Server    string `json:"server"`
			URI       string `json:"uri"`
		}
		if parse(w, r, &req) {
			content, err := s.ReadMCPResource(r.Context(), req.Workspace, req.SessionID, req.Server, req.URI)
			respond(w, content, err)
		}
	})
	handle("GET /v1/mcp/prompts", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		list, err := s.MCPPrompts(r.Context(), q.Get("workspace"), q.Get("session"), q.Get("server"))
		respond(w, list, err)
	})
	handle("POST /v1/mcp/prompts/expand", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Workspace string            `json:"workspace"`
			SessionID string            `json:"sessionId"`
			Server    string            `json:"server"`
			Name      string            `json:"name"`
			Args      map[string]string `json:"args"`
			RawArgs   string            `json:"rawArgs"`
		}
		if parse(w, r, &req) {
			exp, err := s.ExpandMCPPrompt(r.Context(), req.Workspace, req.SessionID, req.Server, req.Name, req.Args, req.RawArgs)
			respond(w, exp, err)
		}
	})
	handle("POST /v1/mcp/servers/{name}/oauth/start", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Workspace string `json:"workspace"`
			SessionID string `json:"sessionId"`
		}
		if parse(w, r, &req) {
			started, err := s.StartMCPOAuth(r.Context(), req.Workspace, req.SessionID, r.PathValue("name"))
			respond(w, started, err)
		}
	})
	handle("POST /v1/mcp/servers/{name}/oauth/wait", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			State string `json:"state"`
		}
		if parse(w, r, &req) {
			status, err := s.WaitMCPOAuth(r.Context(), r.PathValue("name"), req.State)
			respond(w, status, err)
		}
	})
	handle("POST /v1/mcp/servers/{name}/oauth/logout", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Workspace string `json:"workspace"`
			SessionID string `json:"sessionId"`
		}
		if parse(w, r, &req) {
			respond(w, map[string]bool{"ok": true}, s.LogoutMCPOAuth(req.Workspace, req.SessionID, r.PathValue("name")))
		}
	})
	handle("GET /v1/extensions", func(w http.ResponseWriter, r *http.Request) {
		items, err := s.Extensions(r.URL.Query().Get("workspace"), r.URL.Query().Get("session"))
		respond(w, items, err)
	})
	handle("GET /v1/triggers", func(w http.ResponseWriter, _ *http.Request) {
		items, err := s.ListTriggers()
		respond(w, items, err)
	})
	handle("POST /v1/triggers", func(w http.ResponseWriter, r *http.Request) {
		var in app.TriggerInput
		if parse(w, r, &in) {
			tr, err := s.CreateTrigger(in)
			respond(w, tr, err)
		}
	})
	handle("PATCH /v1/triggers/{id}", func(w http.ResponseWriter, r *http.Request) {
		var patch app.TriggerPatch
		if parse(w, r, &patch) {
			tr, err := s.UpdateTrigger(r.PathValue("id"), patch)
			respond(w, tr, err)
		}
	})
	handle("DELETE /v1/triggers/{id}", func(w http.ResponseWriter, r *http.Request) {
		respond(w, map[string]bool{"ok": true}, s.DeleteTrigger(r.PathValue("id")))
	})
	handle("POST /v1/triggers/{id}/run", func(w http.ResponseWriter, r *http.Request) {
		res, err := s.RunTriggerNow(r.Context(), r.PathValue("id"))
		respond(w, res, err)
	})

	// Config, Cost & Workspace Trust
	handle("GET /v1/config", func(w http.ResponseWriter, r *http.Request) {
		res, err := s.Config(r.URL.Query().Get("workspace"), r.URL.Query().Get("session"))
		respond(w, res, err)
	})
	handle("PATCH /v1/config", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Scope     string         `json:"scope"`
			Workspace string         `json:"workspace"`
			SessionID string         `json:"sessionId"`
			Patch     map[string]any `json:"patch"`
		}
		if parse(w, r, &req) {
			res, err := s.PatchConfig(req.Scope, req.Workspace, req.SessionID, req.Patch)
			respond(w, res, err)
		}
	})
	handle("GET /v1/cost", api.cost)
	handle("GET /v1/workspaces/trust", func(w http.ResponseWriter, r *http.Request) {
		st, err := s.WorkspaceTrustStatus(r.URL.Query().Get("workspace"))
		respond(w, st, err)
	})
	handle("PUT /v1/workspaces/trust", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Workspace string `json:"workspace"`
			Trusted   bool   `json:"trusted"`
		}
		if parse(w, r, &req) {
			st, err := s.SetWorkspaceTrust(req.Workspace, req.Trusted)
			respond(w, st, err)
		}
	})
}
func send(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
func respond(w http.ResponseWriter, value any, err error) {
	if err == nil {
		send(w, http.StatusOK, value)
		return
	}
	code := http.StatusInternalServerError
	var input app.InputError
	switch {
	case errors.As(err, &input):
		code = http.StatusBadRequest
	case errors.Is(err, app.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, app.ErrConflict):
		code = http.StatusConflict
	}
	send(w, code, map[string]string{"error": err.Error()})
}
func parseWithLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		respond(w, nil, app.InputError("invalid request: "+err.Error()))
		return false
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		respond(w, nil, app.InputError("expected one JSON object"))
		return false
	}
	return true
}
func parse(w http.ResponseWriter, r *http.Request, v any) bool {
	return parseWithLimit(w, r, v, 512<<10)
}
func (a server) create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Workspace string `json:"workspace"`
		Title     string `json:"title"`
		ProfileID string `json:"profileId"`
		Mode      string `json:"mode"`
		Worktree  bool   `json:"worktree"`
	}
	if !parse(w, r, &req) {
		return
	}
	result, err := a.s.NewSession(r.Context(), req.Workspace, req.Title, req.ProfileID, req.Mode, req.Worktree)
	respond(w, result, err)
}
func (a server) updateSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title    *string `json:"title"`
		Archived *bool   `json:"archived"`
	}
	if !parse(w, r, &req) {
		return
	}
	result, err := a.s.UpdateSession(r.PathValue("session"), req.Title, req.Archived)
	respond(w, result, err)
}
func (a server) sessionFiles(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	files, err := a.s.SessionFiles(r.Context(), r.PathValue("session"), r.URL.Query().Get("q"), limit)
	respond(w, files, err)
}
func (a server) selectModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProfileID string `json:"profileId"`
	}
	if parse(w, r, &req) {
		respond(w, map[string]bool{"ok": true}, a.s.SelectProfile(r.PathValue("session"), req.ProfileID))
	}
}
func (a server) selectPermission(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Permission string `json:"permission"`
	}
	if parse(w, r, &req) {
		respond(w, map[string]bool{"ok": true}, a.s.SelectPermission(r.PathValue("session"), req.Permission))
	}
}
func (a server) selectEffort(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Effort string `json:"effort"`
	}
	if parse(w, r, &req) {
		respond(w, map[string]bool{"ok": true}, a.s.SelectEffort(r.PathValue("session"), req.Effort))
	}
}
func (a server) setGoal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text      string `json:"text"`
		VerifyCmd string `json:"verifyCmd"`
	}
	if parse(w, r, &req) {
		sess, err := a.s.SetGoal(r.PathValue("session"), req.Text, req.VerifyCmd)
		respond(w, sess, err)
	}
}
func (a server) askSideQuestion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Question string `json:"question"`
	}
	if parse(w, r, &req) {
		ans, err := a.s.AskSideQuestion(r.Context(), r.PathValue("session"), req.Question)
		respond(w, ans, err)
	}
}
func (a server) compact(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Instructions string `json:"instructions"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
		if err != nil {
			respond(w, nil, app.InputError("invalid request: "+err.Error()))
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				respond(w, nil, app.InputError("invalid JSON: "+err.Error()))
				return
			}
		}
	}
	result, err := a.s.CompactWithInstructions(r.Context(), r.PathValue("session"), req.Instructions)
	respond(w, result, err)
}
func (a server) reload(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Workspace string `json:"workspace"`
		SessionID string `json:"sessionId"`
	}{
		Workspace: r.URL.Query().Get("workspace"),
		SessionID: r.URL.Query().Get("session"),
	}
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			respond(w, nil, app.InputError("invalid request: "+err.Error()))
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			d := json.NewDecoder(bytes.NewReader(raw))
			d.DisallowUnknownFields()
			if err := d.Decode(&req); err != nil {
				respond(w, nil, app.InputError("invalid request: "+err.Error()))
				return
			}
		}
	}
	res, err := a.s.Reload(r.Context(), req.Workspace, req.SessionID)
	respond(w, res, err)
}
func (a server) cost(w http.ResponseWriter, r *http.Request) {
	rep, err := a.s.CostReport(r.URL.Query().Get("workspace"), r.URL.Query().Get("session"))
	respond(w, rep, err)
}
func (a server) fork(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ThroughSeq int64  `json:"throughSeq"`
		Title      string `json:"title"`
		Worktree   bool   `json:"worktree"`
		Branch     string `json:"branch"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			respond(w, nil, app.InputError("invalid request: "+err.Error()))
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			d := json.NewDecoder(bytes.NewReader(raw))
			d.DisallowUnknownFields()
			if err := d.Decode(&req); err != nil {
				respond(w, nil, app.InputError("invalid request: "+err.Error()))
				return
			}
			var extra any
			if err := d.Decode(&extra); err != io.EOF {
				respond(w, nil, app.InputError("expected one JSON object"))
				return
			}
		}
	}
	result, err := a.s.ForkSessionWithOptions(r.Context(), r.PathValue("session"), req.ThroughSeq, req.Title, req.Worktree, req.Branch)
	respond(w, result, err)
}
func (a server) mergeWorktree(w http.ResponseWriter, r *http.Request) {
	summary, err := a.s.MergeWorktree(r.Context(), r.PathValue("session"))
	respond(w, map[string]string{"summary": summary}, err)
}
func (a server) cleanupWorktree(w http.ResponseWriter, r *http.Request) {
	sess, err := a.s.CleanupWorktree(r.Context(), r.PathValue("session"))
	respond(w, sess, err)
}
func (a server) rewind(w http.ResponseWriter, r *http.Request) {
	var req app.RewindRequest
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			respond(w, nil, app.InputError("invalid request: "+err.Error()))
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			d := json.NewDecoder(bytes.NewReader(raw))
			d.DisallowUnknownFields()
			if err := d.Decode(&req); err != nil {
				respond(w, nil, app.InputError("invalid request: "+err.Error()))
				return
			}
			var extra any
			if err := d.Decode(&extra); err != io.EOF {
				respond(w, nil, app.InputError("expected one JSON object"))
				return
			}
		}
	}
	result, err := a.s.Rewind(r.Context(), r.PathValue("session"), req)
	respond(w, result, err)
}
func (a server) submit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SubmissionID string                `json:"submissionId"`
		Input        string                `json:"input"`
		Attachments  []app.AttachmentInput `json:"attachments"`
	}
	if !parseWithLimit(w, r, &req, 32<<20) {
		return
	}
	result, err := a.s.Submit(r.PathValue("session"), req.SubmissionID, req.Input, req.Attachments)
	respond(w, result, err)
}
func (a server) addInput(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SubmissionID string                `json:"submissionId"`
		Input        string                `json:"input"`
		Kind         string                `json:"kind"`
		Attachments  []app.AttachmentInput `json:"attachments"`
	}
	if !parseWithLimit(w, r, &req, 32<<20) {
		return
	}
	result, err := a.s.AddInput(r.PathValue("run"), req.SubmissionID, req.Input, req.Kind, req.Attachments)
	respond(w, result, err)
}
func (a server) withdrawInput(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("input"), 10, 64)
	if err != nil || id <= 0 {
		respond(w, nil, app.InputError("invalid queued input ID"))
		return
	}
	result, err := a.s.WithdrawInput(r.PathValue("run"), id)
	respond(w, result, err)
}
func (a server) addAgentInput(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SubmissionID string `json:"submissionId"`
		Input        string `json:"input"`
		Kind         string `json:"kind"`
	}
	if parse(w, r, &req) {
		err := a.s.SendAgentInput(r.PathValue("session"), r.PathValue("agent"), req.SubmissionID, req.Input, req.Kind)
		respond(w, map[string]bool{"ok": true}, err)
	}
}
func (a server) answerApproval(w http.ResponseWriter, r *http.Request) {
	var req app.ApprovalAnswer
	if !parse(w, r, &req) {
		return
	}
	result, err := a.s.AnswerApproval(r.PathValue("id"), req)
	respond(w, result, err)
}

type profileInput struct {
	Profile  app.Profile `json:"profile"`
	Key      string      `json:"key"`
	ClearKey bool        `json:"clearKey"`
}

func (a server) save(w http.ResponseWriter, r *http.Request) {
	var input profileInput
	if !parse(w, r, &input) {
		return
	}
	result, err := a.s.SaveProfile(input.Profile, input.Key, input.ClearKey)
	respond(w, result, err)
}
func (a server) setDefault(w http.ResponseWriter, r *http.Request) {
	var req struct{ ProfileID string }
	if parse(w, r, &req) {
		respond(w, map[string]bool{"ok": true}, a.s.Default(req.ProfileID))
	}
}
func (a server) models(w http.ResponseWriter, r *http.Request) {
	var input profileInput
	if !parse(w, r, &input) {
		return
	}
	result, err := a.s.Models(r.Context(), input.Profile, input.Key, input.ClearKey)
	respond(w, result, err)
}
func (a server) probe(w http.ResponseWriter, r *http.Request) {
	var input profileInput
	if !parse(w, r, &input) {
		return
	}
	result, err := a.s.Probe(r.Context(), input.Profile, input.Key, input.ClearKey)
	respond(w, result, err)
}
func (a server) events(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("session")
	serveEvents(w, r, func() error { return a.s.CheckSession(sid) },
		func() (<-chan struct{}, func()) { return a.s.WatchEvents(sid) },
		func(after int64) ([]app.Event, app.Partial, error) { return a.s.SessionEvents(sid, after) })
}

func (a server) agentEvents(w http.ResponseWriter, r *http.Request) {
	sid, id := r.PathValue("session"), r.PathValue("agent")
	serveEvents(w, r, func() error { return a.s.CheckAgent(sid, id) },
		func() (<-chan struct{}, func()) { return a.s.WatchEvents(id) },
		func(after int64) ([]app.Event, app.Partial, error) { return a.s.AgentEvents(sid, id, after) })
}

func serveEvents(w http.ResponseWriter, r *http.Request, check func() error, watch func() (<-chan struct{}, func()), read func(int64) ([]app.Event, app.Partial, error)) {
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = r.URL.Query().Get("after")
	}
	after := int64(0)
	if raw != "" {
		var err error
		after, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || after < 0 {
			respond(w, nil, app.InputError("invalid event cursor"))
			return
		}
	}
	if err := check(); err != nil {
		respond(w, nil, err)
		return
	}
	// Subscribe before the first read so a commit between replay and the wait
	// queues a wakeup. Only persisted IDs advance the reconnect cursor.
	updates, stop := watch()
	defer stop()
	var poll <-chan time.Time
	if updates == nil {
		tick := time.NewTicker(150 * time.Millisecond)
		defer tick.Stop()
		poll = tick.C
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	if _, err := io.WriteString(w, ": connected\n\n"); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}
	keep := time.NewTicker(12 * time.Second)
	defer keep.Stop()
	var batchTimer *time.Timer
	defer func() {
		if batchTimer != nil {
			batchTimer.Stop()
		}
	}()
	var partial uint64
	for {
		started := time.Now()
		_ = rc.SetWriteDeadline(started.Add(10 * time.Second))
		events, latest, err := read(after)
		if err != nil {
			return
		}
		for _, event := range events {
			raw, err := json.Marshal(event)
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.ID, raw); err != nil {
				return
			}
			after = event.ID
		}
		changed := len(events) < 128 && latest.Revision != partial
		if changed {
			raw, err := json.Marshal(latest)
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "event: partial\ndata: %s\n\n", raw); err != nil {
				return
			}
			partial = latest.Revision
		}
		if len(events) > 0 || changed {
			if err := rc.Flush(); err != nil {
				return
			}
		}
		if len(events) == 128 {
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-poll:
		case <-updates:
			// A provider can emit many tiny deltas. Cap reads and full partial
			// frames at roughly one terminal frame without delaying idle streams.
			if delay := time.Until(started.Add(16 * time.Millisecond)); delay > 0 {
				if batchTimer == nil {
					batchTimer = time.NewTimer(delay)
				} else {
					batchTimer.Reset(delay)
				}
				select {
				case <-r.Context().Done():
					return
				case <-batchTimer.C:
				}
			}
			select {
			case <-updates:
			default:
			}
		case <-keep.C:
			_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}
