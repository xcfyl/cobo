package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/run"
)

func estimateTokensFromBytes(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + 3) / 4
}

// ClearSession resets the active conversation context window in-place while preserving
// the session record, title, Git worktree, model profile, permission, effort, and goal.
func (s *Service) ClearSession(sessionID string) (ClearResult, error) {
	if err := s.sessions.Check(sessionID); err != nil {
		return ClearResult{}, err
	}
	return s.sessionHistory.ClearSession(sessionID)
}

// ContextBreakdown estimates token usage across context buckets for /context.
func (s *Service) ContextBreakdown(ctx context.Context, sessionID string) (ContextBreakdown, error) {
	entry, err := s.sessions.Get(sessionID)
	if err != nil {
		return ContextBreakdown{}, err
	}
	profileID := entry.ProfileID
	if profileID == "" {
		profileID, _ = s.models.DefaultID()
	}
	window := 128000
	outReserve := 8192
	if profileID != "" {
		if p, pErr := s.models.Profile(profileID); pErr == nil {
			if p.Context > 0 {
				window = p.Context
			}
			if p.Output > 0 {
				outReserve = p.Output
			}
		}
	}

	cfgRes, _ := s.Config(entry.Workspace, sessionID)
	eff := cfgRes.Effective
	memEnabled := eff.Memory == nil || eff.Memory.Enabled == nil || *eff.Memory.Enabled
	memMaxBytes := 8192
	if eff.Memory != nil && eff.Memory.MaxIndexBytes != nil && *eff.Memory.MaxIndexBytes > 0 {
		memMaxBytes = *eff.Memory.MaxIndexBytes
	}
	deferBuiltins := eff.DeferBuiltinTools == nil || *eff.DeferBuiltinTools

	globalMCP, _ := s.MCPServers()
	mcpOpts, _ := s.mcpReadOptions(entry.Workspace)
	static := s.tools.ContextStatic(ctx, entry.Workspace, globalMCP, mcpOpts, memEnabled, memMaxBytes, deferBuiltins)

	cp, activeMsgs, clearedThrough, err := s.sessionHistory.ActiveContextState(sessionID)
	if err != nil {
		return ContextBreakdown{}, err
	}

	goalBytes := 0
	if strings.TrimSpace(entry.Goal) != "" {
		goalBytes = len(entry.Goal) + len(entry.GoalVerify) + 180
	}

	summaryBytes := len(cp.Summary) + len(cp.Focus)
	if cp.Ledger != nil {
		if raw, mErr := json.Marshal(cp.Ledger); mErr == nil {
			summaryBytes += len(raw)
		}
	}
	historyBytes := summaryBytes
	for _, m := range activeMsgs {
		historyBytes += len(m.Text) + len(m.Reasoning) + 24
		for _, c := range m.Calls {
			historyBytes += len(c.Name) + len(c.Args) + 24
		}
		for _, att := range m.Attachments {
			if att.Kind == "image" {
				historyBytes += 4000 // approximate multimodal image token footprint (~1K tokens)
			}
		}
	}

	snap, _ := s.Snapshot(sessionID)
	lastInput := 0
	for i := len(snap.Runs) - 1; i >= 0; i-- {
		if u := snap.Runs[i].Usage; u != nil && u.LastInputTokens > 0 {
			lastInput = u.LastInputTokens
			if u.ContextWindow > 0 {
				window = u.ContextWindow
			}
			break
		}
	}

	segments := []ContextSegment{
		{Key: "system", Label: "System prompt", Tokens: estimateTokensFromBytes(static.SystemBytes), Bytes: static.SystemBytes},
		{Key: "instructions", Label: "Project instructions (AGENTS.md / CLAUDE.md)", Tokens: estimateTokensFromBytes(static.InstructionsBytes), Bytes: static.InstructionsBytes},
		{Key: "memory", Label: "Persistent memory (MEMORY.md)", Tokens: estimateTokensFromBytes(static.MemoryBytes), Bytes: static.MemoryBytes},
	}
	if goalBytes > 0 {
		segments = append(segments, ContextSegment{
			Key: "goal", Label: "Active session goal", Tokens: estimateTokensFromBytes(goalBytes), Bytes: goalBytes,
		})
	}
	segments = append(segments,
		ContextSegment{Key: "builtin_tools", Label: "Built-in tools", Tokens: estimateTokensFromBytes(static.BuiltinToolsBytes), Bytes: static.BuiltinToolsBytes},
		ContextSegment{Key: "mcp_tools", Label: fmt.Sprintf("MCP tools (%d)", static.MCPToolCount), Tokens: estimateTokensFromBytes(static.MCPToolsBytes), Bytes: static.MCPToolsBytes},
		ContextSegment{Key: "history", Label: fmt.Sprintf("Conversation history (%d msgs)", len(activeMsgs)), Tokens: estimateTokensFromBytes(historyBytes), Bytes: historyBytes},
	)

	estimatedTotal := 0
	for _, seg := range segments {
		estimatedTotal += seg.Tokens
	}
	used := estimatedTotal
	if lastInput > 0 && clearedThrough == 0 {
		used = lastInput
	} else if lastInput > 0 && len(activeMsgs) > 0 {
		// If new messages arrived after clear, check if latest run ran post-clear.
		used = max(estimatedTotal, 0)
	}
	availBudget := max(0, window-outReserve)
	free := max(0, availBudget-used)
	return ContextBreakdown{
		Window:          window,
		OutputReserve:   outReserve,
		Used:            used,
		Free:            free,
		LastInputTokens: lastInput,
		Compacted:       cp.Through > 0 && (cp.Summary != "" || !cp.Ledger.IsEmpty()),
		ClearedThrough:  clearedThrough,
		Segments:        segments,
	}, nil
}

// CostReport returns session-level token/cost telemetry combined with UTC daily spend
// and configured USD budget limits for /cost.
func (s *Service) CostReport(workspace, sessionID string) (CostReport, error) {
	daily, err := s.DailyCostUSD()
	if err != nil {
		return CostReport{}, err
	}
	cfgRes, err := s.Config(workspace, sessionID)
	if err != nil {
		return CostReport{}, err
	}
	report := CostReport{
		DailyCostUSD:    daily,
		MaxRunCostUSD:   cfgRes.Effective.MaxRunCostUSD,
		MaxDailyCostUSD: cfgRes.Effective.MaxDailyCostUSD,
	}
	if sid := strings.TrimSpace(sessionID); sid != "" {
		if err := s.sessions.Check(sid); err != nil {
			return CostReport{}, err
		}
		summary, err := s.sessionHistory.SessionCostSummary(sid)
		if err != nil {
			return CostReport{}, err
		}
		report.Session = &summary
	}
	return report, nil
}

// AskSideQuestion runs an ephemeral, zero-tool read-only Q&A turn using the current
// session's active conversation context without mutating SQLite messages or runs.
func (s *Service) AskSideQuestion(ctx context.Context, sessionID, question string) (SideAnswer, error) {
	question = strings.TrimSpace(question)
	if question == "" || len(question) > 32000 {
		return SideAnswer{}, InputError("provide a side question between 1 and 32000 characters")
	}
	entry, err := s.sessions.Get(sessionID)
	if err != nil {
		return SideAnswer{}, err
	}
	profileID := entry.ProfileID
	if profileID == "" {
		profileID, err = s.models.DefaultID()
		if err != nil {
			return SideAnswer{}, err
		}
	}
	if profileID == "" {
		return SideAnswer{}, InputError("configure a model provider first")
	}
	p, err := s.models.Profile(profileID)
	if err != nil {
		return SideAnswer{}, err
	}
	// Keep side questions fast: disable extended reasoning unless explicitly small.
	p.ReasoningEffort = "off"
	p.ThinkingBudget = 0
	m, err := s.models.Open(p)
	if err != nil {
		return SideAnswer{}, err
	}

	cp, activeMsgs, _, err := s.sessionHistory.ActiveContextState(sessionID)
	if err != nil {
		return SideAnswer{}, err
	}

	var msgs []agent.Message
	if strings.TrimSpace(cp.Summary) != "" {
		msgs = append(msgs, agent.Message{
			Role: "user",
			Text: "Prior conversation summary:\n" + cp.Summary,
		})
	}
	// Convert active history into clean plain text exchanges (no tool call protocol noise)
	// so every provider accepts a pure no-tools side query reliably.
	const maxContextChars = 48000
	var tail []agent.Message
	total := 0
	for i := len(activeMsgs) - 1; i >= 0 && total < maxContextChars; i-- {
		em := activeMsgs[i]
		role := em.Role
		if role != "user" && role != "assistant" {
			continue
		}
		txt := strings.TrimSpace(em.Text)
		if txt == "" {
			continue
		}
		if len(txt) > 6000 {
			txt = strings.ToValidUTF8(txt[:6000], "") + "…"
		}
		total += len(txt)
		tail = append(tail, agent.Message{Role: role, Text: txt})
	}
	for i := len(tail) - 1; i >= 0; i-- {
		msgs = append(msgs, tail[i])
	}
	msgs = append(msgs, agent.Message{Role: "user", Text: question})

	instructions := "You are answering a quick side question (/btw) from the user during an active coding session. " +
		"Reply directly, clearly, and concisely in the user's language using the conversation context provided. " +
		"You have no tools in side-question mode and this exchange is ephemeral (not saved to the main conversation)."

	reply, err := m.Generate(ctx, instructions, msgs, nil, nil)
	if err != nil {
		return SideAnswer{}, err
	}
	var usage *agent.Usage
	if !reply.Usage.Empty() {
		u := reply.Usage
		usage = &u
	}
	return SideAnswer{
		Question: question,
		Answer:   strings.TrimSpace(reply.Text),
		Model:    p.Model,
		Usage:    usage,
	}, nil
}

// AgentRoles returns built-in and discovered custom subagent roles for /agents.
func (s *Service) AgentRoles(workspace, sessionID string) ([]AgentRoleInfo, error) {
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return nil, err
	}
	return run.ListAgentRoles(ws, s.homeDir, s.workspaceTrusted(ws)), nil
}

// MemoryOverview lists transparent Markdown memory files and discovered project/user
// instruction files for /memory.
func (s *Service) MemoryOverview(workspace, sessionID string) (MemoryOverview, error) {
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return MemoryOverview{}, err
	}
	cfgRes, _ := s.Config(ws, sessionID)
	memEnabled := cfgRes.Effective.Memory == nil || cfgRes.Effective.Memory.Enabled == nil || *cfgRes.Effective.Memory.Enabled
	maxIndexBytes := 8192
	if cfgRes.Effective.Memory != nil && cfgRes.Effective.Memory.MaxIndexBytes != nil && *cfgRes.Effective.Memory.MaxIndexBytes > 0 {
		maxIndexBytes = *cfgRes.Effective.Memory.MaxIndexBytes
	}
	ov, err := s.tools.InspectMemory(ws, maxIndexBytes)
	if err != nil {
		return MemoryOverview{}, err
	}
	ov.Enabled = memEnabled
	ov.MaxIndexBytes = maxIndexBytes
	return ov, nil
}

// SaveMemoryEntry creates, updates, or appends a Markdown memory file via /memory.
func (s *Service) SaveMemoryEntry(in MemorySaveInput) (MemoryEntry, error) {
	ws, err := s.resolveWorkspace(in.Workspace, in.SessionID)
	if err != nil {
		return MemoryEntry{}, err
	}
	if strings.TrimSpace(in.Content) == "" {
		return MemoryEntry{}, InputError("memory content must be non-empty")
	}
	return s.tools.SaveMemory(ws, in.Scope, in.File, in.Content, in.Append)
}

// Doctor aggregates environment, sandbox, model, MCP, search/LSP, trust, and config
// diagnostics for /doctor.
func (s *Service) Doctor(ctx context.Context, workspace, sessionID string) (DoctorReport, error) {
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return DoctorReport{}, err
	}
	trustSt, _ := s.WorkspaceTrustStatus(ws)
	cfgRes, _ := s.Config(ws, sessionID)
	env := s.tools.ProbeEnvironment()

	var checks []DoctorCheck

	// 1. OS Sandbox
	if env.SandboxAvailable {
		checks = append(checks, DoctorCheck{
			ID:       "sandbox",
			Category: "security",
			Label:    "OS Sandbox",
			Status:   "ok",
			Summary:  env.SandboxEngine + " available",
		})
	} else {
		checks = append(checks, DoctorCheck{
			ID:         "sandbox",
			Category:   "security",
			Label:      "OS Sandbox",
			Status:     "warn",
			Summary:    env.SandboxEngine + " unavailable (restricted modes cannot isolate shell commands)",
			FixCommand: "/permission",
		})
	}

	// 2. Model profiles
	profiles, defaultID, pErr := s.Profiles()
	if pErr != nil {
		checks = append(checks, DoctorCheck{
			ID:         "model",
			Category:   "model",
			Label:      "Model Provider",
			Status:     "error",
			Summary:    "Failed to load profiles: " + pErr.Error(),
			FixCommand: "/model",
		})
	} else if len(profiles) == 0 {
		checks = append(checks, DoctorCheck{
			ID:         "model",
			Category:   "model",
			Label:      "Model Provider",
			Status:     "error",
			Summary:    "No model provider configured yet",
			Detail:     "Run /model add to configure a provider profile and API key.",
			FixCommand: "/model",
		})
	} else {
		defName := defaultID
		for _, p := range profiles {
			if p.ID == defaultID {
				defName = fmt.Sprintf("%s (%s · %s)", p.Name, p.Model, p.Protocol)
				break
			}
		}
		checks = append(checks, DoctorCheck{
			ID:         "model",
			Category:   "model",
			Label:      "Model Provider",
			Status:     "ok",
			Summary:    fmt.Sprintf("%d profile(s) · default: %s", len(profiles), defName),
			FixCommand: "/model",
		})
	}

	// 3. Workspace Trust & Ignored Settings
	if trustSt.HasProject && !trustSt.Trusted {
		checks = append(checks, DoctorCheck{
			ID:       "trust",
			Category: "security",
			Label:    "Workspace Trust",
			Status:   "warn",
			Summary:  "Untrusted workspace — project MCP, extensions, and executable skills are blocked",
			Detail:   "Use the untrusted workspace banner or Ctrl+P -> Workspace trust to approve.",
		})
	} else if trustSt.HasProject {
		checks = append(checks, DoctorCheck{
			ID:       "trust",
			Category: "security",
			Label:    "Workspace Trust",
			Status:   "ok",
			Summary:  "Project config trusted",
		})
	} else {
		checks = append(checks, DoctorCheck{
			ID:       "trust",
			Category: "security",
			Label:    "Workspace Trust",
			Status:   "ok",
			Summary:  "No executable project config in workspace",
		})
	}

	// 4. MCP Health
	mcpStatuses, mErr := s.MCPHealth(ctx, ws, sessionID)
	if mErr != nil {
		checks = append(checks, DoctorCheck{
			ID:         "mcp",
			Category:   "ecosystem",
			Label:      "MCP Servers",
			Status:     "warn",
			Summary:    "MCP health probe failed: " + mErr.Error(),
			FixCommand: "/mcp",
		})
	} else if len(mcpStatuses) == 0 {
		checks = append(checks, DoctorCheck{
			ID:         "mcp",
			Category:   "ecosystem",
			Label:      "MCP Servers",
			Status:     "ok",
			Summary:    "No MCP servers configured",
			FixCommand: "/mcp",
		})
	} else {
		enabled, healthy, failed, toolTotal := 0, 0, 0, 0
		var badNames []string
		for _, st := range mcpStatuses {
			if !st.Enabled {
				continue
			}
			enabled++
			if st.Healthy {
				healthy++
				toolTotal += len(st.Tools)
			} else {
				failed++
				badNames = append(badNames, st.Name)
			}
		}
		status := "ok"
		summary := fmt.Sprintf("%d/%d enabled healthy · %d tools", healthy, enabled, toolTotal)
		detail := ""
		if failed > 0 {
			status = "error"
			detail = "Unhealthy: " + strings.Join(badNames, ", ")
		}
		checks = append(checks, DoctorCheck{
			ID:         "mcp",
			Category:   "ecosystem",
			Label:      "MCP Servers",
			Status:     status,
			Summary:    summary,
			Detail:     detail,
			FixCommand: "/mcp",
		})
	}

	// 5. Search (ripgrep) & LSP servers
	if env.RipgrepPath != "" {
		checks = append(checks, DoctorCheck{
			ID:       "ripgrep",
			Category: "tools",
			Label:    "Fast Code Search (rg)",
			Status:   "ok",
			Summary:  env.RipgrepPath,
		})
	} else {
		checks = append(checks, DoctorCheck{
			ID:       "ripgrep",
			Category: "tools",
			Label:    "Fast Code Search (rg)",
			Status:   "warn",
			Summary:  "ripgrep (rg) not found in PATH — falling back to built-in pure-Go search",
		})
	}
	if len(env.AvailableLSPs) > 0 {
		checks = append(checks, DoctorCheck{
			ID:       "lsp",
			Category: "tools",
			Label:    "Language Servers (LSP)",
			Status:   "ok",
			Summary:  strings.Join(env.AvailableLSPs, ", "),
		})
	} else {
		checks = append(checks, DoctorCheck{
			ID:         "lsp",
			Category:   "tools",
			Label:      "Language Servers (LSP)",
			Status:     "warn",
			Summary:    "No common LSP binaries detected in PATH (gopls, typescript-language-server, pyright, rust-analyzer)",
			FixCommand: "/config lsp",
		})
	}

	// 6. Skills, Extensions & Custom Roles
	skills, _ := s.Skills(ws, sessionID)
	exts, _ := s.Extensions(ws, sessionID)
	roles := run.ListAgentRoles(ws, s.homeDir, trustSt.Trusted)
	hookCount := 0
	for _, ex := range exts {
		if ex.Enabled {
			hookCount += len(ex.Hooks)
		}
	}
	checks = append(checks, DoctorCheck{
		ID:         "ecosystem",
		Category:   "ecosystem",
		Label:      "Skills, Extensions & Roles",
		Status:     "ok",
		Summary:    fmt.Sprintf("%d skills · %d extensions (%d hooks) · %d agent roles", len(skills), len(exts), hookCount, len(roles)),
		FixCommand: "/skills",
	})

	// 7. Config & Budget Warnings
	if len(cfgRes.IgnoredUntrusted) > 0 {
		checks = append(checks, DoctorCheck{
			ID:         "config",
			Category:   "config",
			Label:      "Layered Config",
			Status:     "warn",
			Summary:    fmt.Sprintf("%d untrusted project setting(s) ignored", len(cfgRes.IgnoredUntrusted)),
			Detail:     "Ignored untrusted keys: " + strings.Join(cfgRes.IgnoredUntrusted, ", "),
			FixCommand: "/config",
		})
	} else {
		checks = append(checks, DoctorCheck{
			ID:         "config",
			Category:   "config",
			Label:      "Layered Config",
			Status:     "ok",
			Summary:    fmt.Sprintf("mode=%s · snapshot=%v", cfgRes.Effective.Mode, cfgRes.Effective.Snapshot == nil || *cfgRes.Effective.Snapshot),
			FixCommand: "/config",
		})
	}

	return DoctorReport{
		Workspace: ws,
		Trusted:   trustSt.Trusted,
		Checks:    checks,
	}, nil
}
