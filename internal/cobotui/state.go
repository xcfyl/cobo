package cobotui

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
)

const maxToolPreviewBytes = 4096

// RewindEvent records a completed session.rewound SSE notification in the timeline.
type RewindEvent struct {
	Event  int64            `json:"event"`
	RunID  string           `json:"runId"`
	Result app.RewindResult `json:"result"`
}

// SessionState holds the client-side projection of a cobod session snapshot plus
// incremental SSE deltas matching protocol/fixtures/session_events.json.
type SessionState struct {
	Snap        app.Snapshot
	Rewound     []RewindEvent
	Loaded      bool
	Version     uint64 // Persisted transcript/layout mutations (messages, tools, todos, approvals, etc.).
	MetaVersion uint64 // Telemetry-only mutations (e.g. run.usage) that never alter transcript blocks.
}

// NewSessionState initializes a SessionState from a hydrated GET /v1/sessions/{id} Snapshot.
func NewSessionState(snap app.Snapshot) *SessionState {
	return &SessionState{Snap: snap, Loaded: true, Version: 1}
}

// ApplyEvent folds one persisted SSE Event into s. Events with ID <= Snap.After are ignored.
func (s *SessionState) ApplyEvent(ev app.Event) bool {
	if s == nil || ev.ID <= s.Snap.After {
		return false
	}
	s.Snap.After = ev.ID
	switch ev.Type {
	case "message.added":
		var msg agent.Entry
		if json.Unmarshal(ev.Data, &msg) == nil {
			s.Snap.Messages = append(s.Snap.Messages, msg)
			if msg.Role == "assistant" && s.Snap.Partial.RunID == ev.RunID {
				s.Snap.Partial = app.Partial{Revision: s.Snap.Partial.Revision}
			}
			if msg.Role == "user" && len(s.Snap.PendingInputs) > 0 {
				for i, pi := range s.Snap.PendingInputs {
					if (ev.RunID == "" || pi.RunID == ev.RunID) && strings.TrimSpace(pi.Text) == strings.TrimSpace(msg.Text) {
						s.Snap.PendingInputs = append(s.Snap.PendingInputs[:i], s.Snap.PendingInputs[i+1:]...)
						break
					}
				}
			}
		}

	case "input.accepted":
		var inp app.RunInput
		if json.Unmarshal(ev.Data, &inp) == nil && inp.ID > 0 {
			exists := false
			for i := range s.Snap.PendingInputs {
				if s.Snap.PendingInputs[i].ID == inp.ID {
					s.Snap.PendingInputs[i] = inp
					exists = true
					break
				}
			}
			if !exists {
				s.Snap.PendingInputs = append(s.Snap.PendingInputs, inp)
			}
		}

	case "input.withdrawn":
		var inp app.RunInput
		if json.Unmarshal(ev.Data, &inp) == nil && inp.ID > 0 {
			kept := s.Snap.PendingInputs[:0]
			for _, pi := range s.Snap.PendingInputs {
				if pi.ID != inp.ID {
					kept = append(kept, pi)
				}
			}
			s.Snap.PendingInputs = kept
		}

	case "tool.pending", "tool.started", "tool.finished":
		var rec app.ToolRecord
		if json.Unmarshal(ev.Data, &rec) == nil {
			s.Snap.Tools = upsertTool(s.Snap.Tools, rec)
		}

	case "tool.output":
		var out app.ToolOutput
		if json.Unmarshal(ev.Data, &out) == nil {
			for i := len(s.Snap.Tools) - 1; i >= 0; i-- {
				if s.Snap.Tools[i].ID == out.CallID {
					s.Snap.Tools[i].Preview = appendPreview(s.Snap.Tools[i].Preview, out.Chunks, maxToolPreviewBytes)
					s.Snap.Tools[i].OutputTruncated = out.Truncated
					break
				}
			}
		}
		// Live tool stdout previews render inside the O(1) Living Workbench; bumping
		// MetaVersion avoids rebuilding the entire transcript on every stdout chunk.
		s.MetaVersion++
		return true

	case "approval.requested", "approval.resolved":
		var appr app.Approval
		if json.Unmarshal(ev.Data, &appr) == nil {
			s.Snap.Approvals = upsertApproval(s.Snap.Approvals, appr)
		}

	case "session.todos":
		var items []app.TodoItem
		if json.Unmarshal(ev.Data, &items) == nil {
			s.Snap.Todos = items
		}

	case "context.compacted":
		var data struct {
			Through  int64  `json:"through"`
			Reason   string `json:"reason"`
			Estimate int    `json:"estimate"`
			Budget   int    `json:"budget"`
		}
		if json.Unmarshal(ev.Data, &data) == nil {
			var stats *agent.CompactStats
			if data.Reason != "" || data.Estimate != 0 || data.Budget != 0 {
				stats = &agent.CompactStats{
					Reason:   data.Reason,
					Estimate: data.Estimate,
					Budget:   data.Budget,
				}
			}
			s.Snap.Compactions = append(s.Snap.Compactions, app.Compaction{
				Event:   ev.ID,
				RunID:   ev.RunID,
				Through: data.Through,
				Stats:   stats,
			})
		}

	case "run.usage":
		var usage app.RunUsage
		if json.Unmarshal(ev.Data, &usage) == nil {
			for i := len(s.Snap.Runs) - 1; i >= 0; i-- {
				if s.Snap.Runs[i].ID == ev.RunID {
					u := usage
					s.Snap.Runs[i].Usage = &u
					break
				}
			}
		}
		s.MetaVersion++
		return true

	case "context.cleared":
		var data struct {
			Through int64 `json:"through"`
		}
		if json.Unmarshal(ev.Data, &data) == nil {
			s.Snap.ClearedThrough = data.Through
			s.Snap.Todos = nil
			s.Rewound = nil
		}

	case "session.rewound":
		var res app.RewindResult
		if json.Unmarshal(ev.Data, &res) == nil {
			if res.CheckpointID > 0 {
				kept := s.Snap.Checkpoints[:0]
				for _, cp := range s.Snap.Checkpoints {
					if cp.ID < res.CheckpointID {
						kept = append(kept, cp)
					}
				}
				s.Snap.Checkpoints = kept
			}
			if res.Target == "conversation" || res.Target == "both" {
				kept := s.Snap.Messages[:0]
				for _, m := range s.Snap.Messages {
					if m.Seq <= res.ThroughSeq {
						kept = append(kept, m)
					}
				}
				s.Snap.Messages = kept
				if s.Snap.ClearedThrough > res.ThroughSeq {
					s.Snap.ClearedThrough = 0
				}
			}
			runID := ev.RunID
			if runID == "" {
				runID = res.RunID
			}
			s.Rewound = append(s.Rewound, RewindEvent{Event: ev.ID, RunID: runID, Result: res})
		}

	case "subagent.updated":
		var sub app.SubagentEvent
		if json.Unmarshal(ev.Data, &sub) == nil {
			s.Snap.Agents = upsertSubagent(s.Snap.Agents, sub)
		}

	case "run.queued", "run.started", "run.waiting", "run.resumed",
		"run.completed", "run.failed", "run.cancelled", "run.interrupted":
		var r app.Run
		if json.Unmarshal(ev.Data, &r) == nil {
			s.Snap.Runs = upsertRun(s.Snap.Runs, r)
			if r.State != "queued" && r.State != "running" && s.Snap.Partial.RunID == r.ID {
				s.Snap.Partial = app.Partial{Revision: s.Snap.Partial.Revision}
			}
			if r.State == "completed" || r.State == "failed" || r.State == "cancelled" || r.State == "interrupted" {
				if len(s.Snap.PendingInputs) > 0 {
					kept := s.Snap.PendingInputs[:0]
					for _, pi := range s.Snap.PendingInputs {
						if pi.RunID != r.ID {
							kept = append(kept, pi)
						}
					}
					s.Snap.PendingInputs = kept
				}
			}
		}
	}
	s.Version++
	return true
}

// ApplyPartial updates the ephemeral streaming partial when revision advances.
func (s *SessionState) ApplyPartial(p app.Partial) bool {
	if s == nil || p.Revision < s.Snap.Partial.Revision || p == s.Snap.Partial {
		return false
	}
	s.Snap.Partial = p
	return true
}

// ActiveRun returns the latest run if queued, running, or waiting for approval.
func (s *SessionState) ActiveRun() *app.Run {
	if s == nil || len(s.Snap.Runs) == 0 {
		return nil
	}
	last := &s.Snap.Runs[len(s.Snap.Runs)-1]
	if last.State == "queued" || last.State == "running" || last.State == "waiting" {
		return last
	}
	return nil
}

// PendingApproval returns the unanswered Approval belonging to the active waiting run.
func (s *SessionState) PendingApproval() *app.Approval {
	if s == nil || len(s.Snap.Runs) == 0 {
		return nil
	}
	last := &s.Snap.Runs[len(s.Snap.Runs)-1]
	if last.State != "waiting" {
		return nil
	}
	for i := range s.Snap.Approvals {
		a := &s.Snap.Approvals[i]
		if a.RunID == last.ID && a.Approve == nil {
			return a
		}
	}
	return nil
}

// ToolByID looks up the live ToolRecord for a call ID.
func (s *SessionState) ToolByID(callID string) *app.ToolRecord {
	if s == nil {
		return nil
	}
	for i := len(s.Snap.Tools) - 1; i >= 0; i-- {
		if s.Snap.Tools[i].ID == callID {
			return &s.Snap.Tools[i]
		}
	}
	return nil
}

// ToolResultMap builds a callID -> Entry lookup across all tool messages.
func (s *SessionState) ToolResultMap() map[string]agent.Entry {
	out := make(map[string]agent.Entry, len(s.Snap.Tools))
	if s == nil {
		return out
	}
	for _, m := range s.Snap.Messages {
		if m.Role == "tool" && m.CallID != "" {
			out[m.CallID] = m
		}
	}
	return out
}

// ContextUsage summarizes the latest turn's token footprint for the optical MeterBar and footer.
type ContextUsage struct {
	HasData       bool
	Compacted     bool
	LastInput     int
	ContextWindow int
	Ratio         float32
	CachePct      int
	CostUSD       float64
	CacheSavedUSD float64
	Label         string
	FooterText    string
	Warning       bool
}

// ComputeContextUsage derives token ratio, cache hit %, and compaction state from the latest run.
func (s *SessionState) ComputeContextUsage(fallbackWindow int) ContextUsage {
	if s == nil {
		return ContextUsage{}
	}
	var usage *app.RunUsage
	for i := len(s.Snap.Runs) - 1; i >= 0; i-- {
		if s.Snap.Runs[i].Usage != nil {
			usage = s.Snap.Runs[i].Usage
			break
		}
	}
	if usage == nil {
		return ContextUsage{}
	}
	var lastAssistantSeq int64
	for i := len(s.Snap.Messages) - 1; i >= 0; i-- {
		if s.Snap.Messages[i].Role == "assistant" {
			lastAssistantSeq = s.Snap.Messages[i].Seq
			break
		}
	}
	var latestThrough int64
	for _, c := range s.Snap.Compactions {
		if c.Through > latestThrough {
			latestThrough = c.Through
		}
	}
	compacted := latestThrough > 0 && lastAssistantSeq > 0 && latestThrough >= lastAssistantSeq
	cleared := s.Snap.ClearedThrough > 0 && lastAssistantSeq <= s.Snap.ClearedThrough

	cu := ContextUsage{
		HasData:       true,
		Compacted:     compacted,
		LastInput:     usage.LastInputTokens,
		ContextWindow: usage.ContextWindow,
	}
	for _, rn := range s.Snap.Runs {
		if rn.Usage != nil {
			cu.CostUSD += rn.Usage.EstimatedCostUSD
			cu.CacheSavedUSD += rn.Usage.CacheSavedUSD
		}
	}
	if cu.ContextWindow <= 0 {
		cu.ContextWindow = fallbackWindow
	}
	if cleared {
		cu.LastInput = 0
		cu.Label = "cleared"
		cu.FooterText = "cleared"
		return cu
	}
	if cu.LastInput > 0 && usage.LastCacheReadTokens > 0 {
		cu.CachePct = min(100, int(math.Round(float64(usage.LastCacheReadTokens)/float64(cu.LastInput)*100)))
	} else if usage.InputTokens > 0 && usage.CacheReadTokens > 0 {
		cu.CachePct = min(100, int(math.Round(float64(usage.CacheReadTokens)/float64(usage.InputTokens)*100)))
	}
	if compacted {
		cu.Label = "compacted"
		cu.FooterText = "compacted"
		return cu
	}
	if cu.LastInput > 0 && cu.ContextWindow > 0 {
		ratio := float64(cu.LastInput) / float64(cu.ContextWindow)
		if ratio > 1 {
			ratio = 1
		}
		cu.Ratio = float32(ratio)
		pct := min(100, int(math.Round(ratio*100)))
		cu.Label = fmt.Sprintf("%s / %s tokens", formatCompactTokens(cu.LastInput), formatCompactTokens(cu.ContextWindow))
		if pct >= 80 {
			cu.Warning = true
			cu.FooterText = fmt.Sprintf("%d%% ctx · /compact", pct)
		} else {
			cu.FooterText = fmt.Sprintf("%d%% ctx", pct)
		}
	} else if cu.LastInput > 0 {
		cu.Label = formatCompactTokens(cu.LastInput) + " tokens"
		cu.FooterText = formatCompactTokens(cu.LastInput) + " ctx"
	}
	return cu
}

// ChangedFileStat aggregates modified file stats extracted from completed edit_file/apply_patch calls.
type ChangedFileStat struct {
	Path    string
	Added   int
	Removed int
	Diff    *diffview.Diff
}

// ChangedFilesFromHistory extracts unique edited files from assistant tool calls in order.
func (s *SessionState) ChangedFilesFromHistory() []ChangedFileStat {
	if s == nil {
		return nil
	}
	results := s.ToolResultMap()
	toolState := make(map[string]string, len(s.Snap.Tools))
	var rewritten map[string]json.RawMessage
	for _, record := range s.Snap.Tools {
		toolState[record.ID] = record.State
		if len(record.EffectiveArgs) != 0 {
			if rewritten == nil {
				rewritten = make(map[string]json.RawMessage)
			}
			rewritten[record.ID] = record.EffectiveArgs
		}
	}
	byPath := make(map[string]int)
	var out []ChangedFileStat
	addStat := func(p string, add, rem int, d *diffview.Diff) {
		p = CleanText(strings.TrimSpace(p))
		if p == "" {
			return
		}
		if idx, ok := byPath[p]; ok {
			out[idx].Added += add
			out[idx].Removed += rem
			if d != nil {
				out[idx].Diff = d
			}
			return
		}
		byPath[p] = len(out)
		out = append(out, ChangedFileStat{Path: p, Added: add, Removed: rem, Diff: d})
	}
	for _, m := range s.Snap.Messages {
		if m.Role != "assistant" {
			continue
		}
		for _, c := range m.Calls {
			if st, ok := toolState[c.ID]; ok && (st == "pending" || st == "running" || st == "failed" || st == "invalid" || st == "denied" || st == "cancelled" || st == "not_started" || st == "unknown") {
				continue
			}
			if res, ok := results[c.ID]; ok && res.Failed {
				continue
			}
			if effective := rewritten[c.ID]; len(effective) != 0 {
				c.Args = effective
			}
			switch c.Name {
			case "edit_file", "write_file", "apply_patch":
				args := decodeArgs(c.Args)
				resText := ""
				if res, ok := results[c.ID]; ok {
					resText = res.Text
				}
				diffs := buildEditDiffs(c.Name, args, resText)
				if len(diffs) > 0 {
					for i := range diffs {
						d := diffs[i]
						addStat(d.Path, d.Added, d.Removed, &d)
					}
				} else if c.Name == "apply_patch" {
					files, _ := args["files"].([]any)
					for _, raw := range files {
						if fm, ok := raw.(map[string]any); ok {
							p, _ := fm["path"].(string)
							addStat(p, 0, 0, nil)
						}
					}
				}
			}
		}
	}
	return out
}

// IsSubagentRunning reports whether a subagent is still active.
func IsSubagentRunning(a app.SubagentEvent) bool {
	return a.Phase == "queued" || a.Phase == "started" || a.Phase == "running"
}

// ModeOption defines a supported Cobo execution mode.
type ModeOption struct {
	ID            string
	Short         string
	Label         string
	LabelZH       string
	Description   string
	DescriptionZH string
}

// ExecutionModes mirrors internal/app/session modes.
var ExecutionModes = []ModeOption{
	{ID: "workspace-write", Short: "write", Label: "Write (Sandbox)", LabelZH: "Write 沙箱", Description: "Default · workspace & /tmp auto-allowed, external writes blocked", DescriptionZH: "默认 · 工作区与 /tmp 免审批，越界由沙箱拦截"},
	{ID: "read-only", Short: "plan", Label: "Plan (Read-only)", LabelZH: "Plan 只读", Description: "Read-only analysis and planning; blocks file edits and writes", DescriptionZH: "只读分析与规划方案，禁止修改文件与沙箱外写入"},
	{ID: "full-access", Short: "full", Label: "Full Access", LabelZH: "Full 完全访问", Description: "Disable OS sandbox; full local filesystem and network access", DescriptionZH: "关闭系统沙箱，允许完整本机访问与网络"},
}

func ModeLabel(id string) string {
	return ModeLabelLoc(i18n.EnUS, id)
}

func ModeLabelLoc(loc i18n.Bundle, id string) string {
	for _, m := range ExecutionModes {
		if m.ID == id {
			return trLoc(loc, m.Label, m.LabelZH)
		}
	}
	return trLoc(loc, "Write (Sandbox)", "Write 沙箱")
}

func ModeShort(id string) string {
	for _, m := range ExecutionModes {
		if m.ID == id {
			return m.Short
		}
	}
	return "write"
}

func NextMode(current string) string {
	switch current {
	case "read-only":
		return "full-access"
	case "full-access":
		return "workspace-write"
	default:
		return "read-only"
	}
}

// FormatRewindSummary produces a concise summary for session.rewound events.
func FormatRewindSummary(res app.RewindResult) string {
	return FormatRewindSummaryLoc(i18n.EnUS, res)
}

func FormatRewindSummaryLoc(loc i18n.Bundle, res app.RewindResult) string {
	var parts []string
	if res.DeletedMessages > 0 {
		parts = append(parts, trLoc(loc, fmt.Sprintf("rewound %d msgs", res.DeletedMessages), fmt.Sprintf("回退 %d 条消息", res.DeletedMessages)))
	}
	if len(res.Restored) > 0 {
		parts = append(parts, trLoc(loc, fmt.Sprintf("restored %d files", len(res.Restored)), fmt.Sprintf("恢复 %d 个文件", len(res.Restored))))
	}
	if len(res.Removed) > 0 {
		parts = append(parts, trLoc(loc, fmt.Sprintf("removed %d files", len(res.Removed)), fmt.Sprintf("移除 %d 个文件", len(res.Removed))))
	}
	if len(parts) == 0 {
		return trLoc(loc, "Rewind made no changes.", "回滚未产生改动。")
	}
	all := make([]string, 0, len(res.Restored)+len(res.Removed))
	for _, f := range res.Restored {
		all = append(all, CleanText(f))
	}
	for _, f := range res.Removed {
		all = append(all, CleanText(f))
	}
	if len(all) == 0 {
		if isZH(loc) {
			return "已回滚：" + strings.Join(parts, "，")
		}
		return "Rewound: " + strings.Join(parts, ", ")
	}
	extra := ""
	if len(all) > 4 {
		all = all[:4]
		extra = "…"
	}
	if isZH(loc) {
		return fmt.Sprintf("已回滚：%s（%s%s）", strings.Join(parts, "，"), strings.Join(all, ", "), extra)
	}
	return fmt.Sprintf("Rewound: %s (%s%s)", strings.Join(parts, ", "), strings.Join(all, ", "), extra)
}

func formatCompactTokens(tokens int) string {
	if tokens >= 1_000_000 {
		s := fmt.Sprintf("%.1f", float64(tokens)/1_000_000)
		return strings.TrimSuffix(s, ".0") + "M"
	}
	if tokens >= 1_000 {
		s := fmt.Sprintf("%.1f", float64(tokens)/1_000)
		return strings.TrimSuffix(s, ".0") + "k"
	}
	return fmt.Sprintf("%d", tokens)
}

// appendPreview appends new tool stdout chunks into prev and trims in-place to
// maxBytes without allocating a fresh slice or copying chunk strings to []byte.
func appendPreview(prev, added []agent.OutputChunk, maxBytes int) []agent.OutputChunk {
	if len(added) == 0 {
		return prev
	}
	prev = append(prev, added...)
	rem := maxBytes
	for i := len(prev) - 1; i >= 0; i-- {
		s := prev[i].Text
		if len(s) > rem {
			cut := len(s) - rem
			for cut < len(s) && (s[cut]&0xc0) == 0x80 {
				cut++
			}
			dropIdx := i + 1
			if cut < len(s) {
				prev[i].Text = s[cut:]
				dropIdx = i
			}
			if dropIdx > 0 {
				kept := copy(prev, prev[dropIdx:])
				clear(prev[kept:])
				prev = prev[:kept]
			}
			return prev
		}
		rem -= len(s)
		if rem == 0 {
			if i > 0 {
				kept := copy(prev, prev[i:])
				clear(prev[kept:])
				prev = prev[:kept]
			}
			return prev
		}
	}
	return prev
}

// trimPreview keeps the trailing maxBytes of chunks without splitting a UTF-8 code point.
func trimPreview(chunks []agent.OutputChunk, maxBytes int) []agent.OutputChunk {
	rem := maxBytes
	for i := len(chunks) - 1; i >= 0; i-- {
		s := chunks[i].Text
		if len(s) > rem {
			cut := len(s) - rem
			for cut < len(s) && (s[cut]&0xc0) == 0x80 {
				cut++
			}
			keepLead := cut < len(s)
			n := len(chunks) - (i + 1)
			if keepLead {
				n++
			}
			tail := make([]agent.OutputChunk, 0, n)
			if keepLead {
				cp := chunks[i]
				cp.Text = s[cut:]
				tail = append(tail, cp)
			}
			tail = append(tail, chunks[i+1:]...)
			return tail
		}
		rem -= len(s)
		if rem == 0 {
			if i == 0 {
				return chunks
			}
			tail := make([]agent.OutputChunk, len(chunks)-i)
			copy(tail, chunks[i:])
			return tail
		}
	}
	return chunks
}

func upsertTool(items []app.ToolRecord, item app.ToolRecord) []app.ToolRecord {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].ID == item.ID {
			items[i] = item
			return items
		}
	}
	return append(items, item)
}

func upsertApproval(items []app.Approval, item app.Approval) []app.Approval {
	for i := range items {
		if items[i].ID == item.ID {
			items[i] = item
			return items
		}
	}
	return append(items, item)
}

func upsertSubagent(items []app.SubagentEvent, item app.SubagentEvent) []app.SubagentEvent {
	for i := range items {
		if items[i].ID == item.ID {
			items[i] = item
			return items
		}
	}
	return append(items, item)
}

func upsertRun(items []app.Run, item app.Run) []app.Run {
	for i := range items {
		if items[i].ID == item.ID {
			items[i] = item
			return items
		}
	}
	return append(items, item)
}

func decodeArgs(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// TUILocalState holds terminal-only UI preferences owned exclusively by the
// TUI client (~/.cobo/tui.json), kept separate from cobod's config.json so
// client-specific chrome never collides with daemon schema or other clients.
type TUILocalState struct {
	Transparent *bool `json:"transparent,omitempty"`
	SideOpen    *bool `json:"sideOpen,omitempty"`
}

// TUILocalPath returns the TUI-local state file path (<COBO_HOME>/tui.json).
func TUILocalPath(homeDir string) string {
	dir, err := HomeDir(homeDir)
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "tui.json")
}

// LoadTUILocalState reads TUI-only preferences from <COBO_HOME>/tui.json.
func LoadTUILocalState(homeDir string) TUILocalState {
	p := TUILocalPath(homeDir)
	if p == "" {
		return TUILocalState{}
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return TUILocalState{}
	}
	var st TUILocalState
	if json.Unmarshal(raw, &st) != nil {
		return TUILocalState{}
	}
	return st
}

// SaveTUILocalState atomically persists TUI-only preferences to <COBO_HOME>/tui.json.
func SaveTUILocalState(homeDir string, st TUILocalState) error {
	p := TUILocalPath(homeDir)
	if p == "" {
		return nil
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".tui-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, p)
}

// Prefs combines cross-client UI preferences (from ~/.cobo/config.json) with
// TUI-only local preferences (from ~/.cobo/tui.json, falling back to legacy config.json).
type Prefs struct {
	ThemeID     string `json:"themeId,omitempty"`
	Language    string `json:"language,omitempty"`
	Transparent bool   `json:"transparent,omitempty"`
	SideOpen    *bool  `json:"sideOpen,omitempty"`
	SplitDiff   *bool  `json:"splitDiff,omitempty"`
}

func LoadPrefs(homeDir string) Prefs {
	var p Prefs
	if res, err := config.Load(config.LoadOptions{HomeDir: homeDir}); err == nil && res.Effective.UI != nil {
		ui := res.Effective.UI
		p.ThemeID = ui.ThemeID
		p.Language = ui.Language
		p.SplitDiff = ui.SplitDiff
		// Legacy fallback for pre-v0.1.16 config.json entries before tui.json existed.
		if ui.Transparent != nil {
			p.Transparent = *ui.Transparent
		}
		p.SideOpen = ui.SideOpen
	}
	local := LoadTUILocalState(homeDir)
	if local.Transparent != nil {
		p.Transparent = *local.Transparent
	}
	if local.SideOpen != nil {
		v := *local.SideOpen
		p.SideOpen = &v
	}
	return p
}

// SavePrefs writes cross-client preferences to config.json and TUI-local state to tui.json.
// Live TUI sessions route cross-client writes through cobod (PATCH /v1/config) instead of
// calling SavePrefs directly.
func SavePrefs(homeDir string, p Prefs) error {
	dir, err := HomeDir(homeDir)
	if err != nil {
		return err
	}
	local := TUILocalState{
		Transparent: boolPtr(p.Transparent),
		SideOpen:    p.SideOpen,
	}
	if err := SaveTUILocalState(homeDir, local); err != nil {
		return err
	}
	patch := map[string]any{}
	if strings.TrimSpace(p.ThemeID) != "" {
		patch["ui.themeId"] = p.ThemeID
	}
	if strings.TrimSpace(p.Language) != "" {
		patch["ui.language"] = p.Language
	}
	if p.SplitDiff != nil {
		patch["ui.splitDiff"] = *p.SplitDiff
	}
	if len(patch) == 0 {
		return nil
	}
	_, err = config.PatchFile(config.GlobalPath(dir), patch, 0o600)
	return err
}

func boolPtr(v bool) *bool { return &v }

const maxPersistedHistory = 200

// LoadPromptHistory reads persisted TUI prompt history from <COBO_HOME>/history.json.
func LoadPromptHistory(homeDir string) []string {
	dir, err := HomeDir(homeDir)
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, "history.json"))
	if err != nil {
		return nil
	}
	var items []string
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	if len(items) > maxPersistedHistory {
		items = items[len(items)-maxPersistedHistory:]
	}
	return items
}

// SavePromptHistory atomically persists TUI prompt history to <COBO_HOME>/history.json (0600).
func SavePromptHistory(homeDir string, items []string) error {
	dir, err := HomeDir(homeDir)
	if err != nil {
		return err
	}
	if len(items) > maxPersistedHistory {
		items = items[len(items)-maxPersistedHistory:]
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, "history.json")
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
