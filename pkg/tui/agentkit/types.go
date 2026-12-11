// Package agentkit provides a domain-agnostic, zero-backend-dependency Agent UI
// component kit implementing the Chronicle Tape design grammar over pkg/tui/ui
// and pkg/tui/widget. Any Go coding agent or MCP client can compose individual
// primitives (TranscriptView, AgentComposer, ApprovalDock, QuestionWizard,
// SubagentTree, TodoStrip, QueueStrip, ContextMeter) or mount the batteries-included
// Shell in under 60 lines of Go.
package agentkit

import (
	"fmt"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// BlockKind classifies one incremental entry inside TranscriptView.
type BlockKind uint8

const (
	BlockUserTurn BlockKind = iota
	BlockAssistant
	BlockReasoning
	BlockToolGroup
	BlockWorkBeat
	BlockDiff
	BlockSubagentTree
	BlockNotice
	BlockCustom
)

// ToolCall describes a single tool invocation rendered inside BlockToolGroup or BlockWorkBeat.
type ToolCall struct {
	ID           string
	Name         string
	Args         map[string]any
	Result       string
	Outcome      string   // optional concise single-line Outcome Echo (e.g. "14 packages passed" / error line)
	OutcomeLines []string // optional 1–3 concise factual echo lines when settled
	OmittedLines int      // number of additional output lines omitted beyond OutcomeLines
	Preview      []string // optional live stdout/stderr tail lines while running
	State        string   // "pending" | "running" | "completed" | "failed"
	DurationMs   int64
	SpillRef     string // optional external full-log identifier (e.g. "@spill/...")
}

// BeatStep represents one chronological reasoning+tool step folded inside a BlockWorkBeat.
type BeatStep struct {
	Reasoning  string
	Calls      []ToolCall
	DurationMs int64
}

// WorkBeatSummary captures honest, structured metrics and chronological steps for a
// distilled multi-step exploration chapter or anti-flood command group.
type WorkBeatSummary struct {
	Kind               string // "" / "explore" (read-only recon) | "commands" (anti-flood earlier commands)
	Title              string // Authentic chapter headline or empty for honest auto-summary
	ActiveCall         *ToolCall
	Reads              int
	Searches           int
	Lists              int
	Commands           int
	Edits              int
	Subagents          int
	Other              int
	RecoveredErrors    int
	HasUnresolvedError bool
	TotalMs            int64
	SampleFiles        []string
	Steps              []BeatStep
}

// WorkbenchState drives the unified Living Workbench stage anchored above the
// Composer Cockpit during active runs, merging Todo progress, cognitive phase,
// shared-grammar micro-counters, and a 1–2 line rolling subtitle/preview window.
type WorkbenchState struct {
	Active          bool
	ActiveBeatID    string
	Phase           string // "requesting" | "thinking" | "working" | "verifying" | "retrying" | "compacting"
	Attempt         int
	Headline        string // Authentic active Todo headline, if any
	ThoughtLine     string // Latest rolling single-line reasoning subtitle
	ActiveTool      *ToolCall
	Reads           int
	Searches        int
	Lists           int
	Commands        int
	Edits           int
	RecoveredErrors int
	StepCount       int
	Elapsed         time.Duration
}

// isToolFailedState classifies terminal tool failure statuses (including invalid args,
// policy/user denial, and unknown crash recovery outcomes) uniformly as failed.
func isToolFailedState(st string) bool {
	return st == "failed" || st == "invalid" || st == "denied" || st == "unknown"
}

// ToCallInfo converts tc into a toolrender.CallInfo descriptor.
func (tc ToolCall) ToCallInfo() toolrender.CallInfo {
	return toolrender.CallInfo{
		Name:       tc.Name,
		Args:       tc.Args,
		Result:     tc.Result,
		Failed:     isToolFailedState(tc.State),
		DurationMs: tc.DurationMs,
	}
}

// SubagentInfo represents a delegated subagent displayed inside SubagentTree.
type SubagentInfo struct {
	ID      string
	Role    string
	Model   string
	State   string // "running" | "completed" | "failed" | "cancelled"
	Turn    int
	Summary string
	Elapsed time.Duration
}

// Block is an immutable, keyed transcript unit measured & painted lazily by VirtualList.
type Block struct {
	ID         string
	Kind       BlockKind
	CustomKind string // used when Kind == BlockCustom
	Turn       int    // 1-based user turn number for BlockUserTurn
	Badge      string // optional right-aligned badge (e.g. "⟲ cp1")
	Title      string
	Text       string
	Reasoning  string // optional Tier-1 reasoning attached to milestones (revealed on expand or Ctrl+R)
	DurationMs int64  // optional duration in milliseconds (e.g. "Thought · 2.4s")
	Streaming  bool
	Calls      []ToolCall
	Beat       *WorkBeatSummary // populated when Kind == BlockWorkBeat
	Diff       *diffview.Diff
	Subagents  []SubagentInfo
	Tone       widget.Tone
	Data       any
}

// DecisionKind classifies the user's choice on an ApprovalRequest.
type DecisionKind uint8

const (
	DecisionAllowOnce DecisionKind = iota
	DecisionAllowSession
	DecisionAllowAlways
	DecisionDeny
)

// Decision is passed to OnApprove when the user resolves an ApprovalDock.
type Decision struct {
	Kind DecisionKind
	Note string
}

// ApprovalRequest describes a pending human-in-the-loop confirmation gate.
type ApprovalRequest struct {
	ID            string
	ToolName      string
	Headline      string
	Detail        string
	SuggestedRule string
	AllowSession  bool // show 4-tier choices (once / session / rule / deny)
	PendingCount  int  // >1 renders a (+N) backlog indicator
	Risk          widget.Tone
	Diff          *diffview.Diff
}

// QuestionItem defines one structured question inside QuestionWizard.
type QuestionItem struct {
	Question    string
	Options     []string
	MultiSelect bool
	AllowCustom bool
}

// QuestionSet groups 1..N questions into a tabbed interactive pause card.
type QuestionSet struct {
	ID    string
	Items []QuestionItem
}

// TodoItem represents one step inside TodoStrip.
type TodoItem struct {
	ID      string
	Content string
	Status  string // "pending" | "in_progress" | "completed"
}

// QueuedInput represents a buffered user message waiting to steer or follow up.
type QueuedInput struct {
	ID    string
	Text  string
	Steer bool
}

// Attachment represents a staged image or file chip attached to AgentComposer.
type Attachment struct {
	Label     string
	Kind      string // "image" | "file"
	Path      string
	SizeBytes int64
}

// SubmitEvent is emitted when the user submits a prompt from AgentComposer.
type SubmitEvent struct {
	Text        string // fully expanded text (pills replaced by payloads)
	DisplayText string // compact visible text with pill labels
	Steer       bool
	Attachments []Attachment
}

// RunStatus summarizes live agent telemetry rendered in TopBar and ContextMeter.
type RunStatus struct {
	SessionTitle     string
	Model            string
	Mode             string
	Workspace        string
	Branch           string
	ConnState        string // optional: "connecting" | "connected" | "reconnecting" | "error"
	Phase            string // e.g. "idle", "requesting", "retrying", "streaming"
	Attempt          int    // retry attempt count when Phase == "retrying"
	Running          bool
	HasActiveTool    bool
	Elapsed          time.Duration
	ContextUsed      int
	ContextWindow    int
	CacheHitRatio    float32 // 0..1
	Compacted        bool
	DiffFiles        int
	SubagentsRunning int
	CostUSD          float64
	ShowCost         bool
}

// RecentSession describes a clickable session shortcut shown on WelcomeView.
type RecentSession struct {
	ID      string
	Title   string
	Updated string
}

// DefaultToolRegistry returns a toolrender.Registry initialized with optional locale
// (defaults to i18n.EnUS).
func DefaultToolRegistry(loc ...i18n.Bundle) *toolrender.Registry {
	if len(loc) > 0 {
		return toolrender.NewLocalizedRegistry(loc[0])
	}
	return toolrender.NewDefaultRegistry()
}

// TapeGrid defines the shared Hybrid Gallery Stage alignment guides across TopBar,
// WelcomeView, TranscriptView, StatusStrips, ComposerDock, ApprovalDock, and QuestionWizard.
//
// Responsive proportions (DESIGN.md §2):
//   - Narrow (< 64 cols): compact full-bleed stage (PadX=1, SpineOff=0, TextOff=2).
//   - Standard (64..108 cols): full width with crisp 3-col margins.
//   - Wide (> 108 cols): centered Swiss editorial stage (max FrameW=102) with symmetrical
//     margins — including inline Diff Cards so the entire timeline preserves a razor-straight
//     vertical silhouette (wide lines pan horizontally inside the card with sticky gutters).
type TapeGrid struct {
	PadX     int
	SpineOff int
	TextOff  int
	FrameW   int
	ProseW   int
	DiffX    int
	DiffW    int
	ScrollX  int
}

const (
	// MaxEditorialFrameW caps the centered reading/composer/diff column on wide terminals
	// for optimal editorial reading measure and calm symmetrical side margins.
	MaxEditorialFrameW = 102
)

// ComputeTapeGrid computes responsive Hybrid Gallery Stage alignment guides for screenW.
func ComputeTapeGrid(screenW int) TapeGrid {
	if screenW < 64 {
		padX, spineOff, textOff := 1, 0, 2
		frameW := max(12, screenW-padX*2)
		proseW := max(12, frameW-textOff)
		return TapeGrid{
			PadX:     padX,
			SpineOff: spineOff,
			TextOff:  textOff,
			FrameW:   frameW,
			ProseW:   proseW,
			DiffX:    padX,
			DiffW:    frameW,
			ScrollX:  max(0, screenW-1),
		}
	}

	// Swiss-grid optical alignment: 1 crisp space between single-cell geometric spine
	// markers (◇ / ▪ / ● / ◆ / ❯) and the unified vertical reading axis.
	spineOff, textOff := 3, 5
	padX := 3
	frameW := max(12, screenW-padX*2)
	if screenW > MaxEditorialFrameW+6 {
		frameW = MaxEditorialFrameW
		padX = (screenW - frameW) / 2
	}
	proseW := max(12, frameW-textOff)

	return TapeGrid{
		PadX:     padX,
		SpineOff: spineOff,
		TextOff:  textOff,
		FrameW:   frameW,
		ProseW:   proseW,
		DiffX:    padX,
		DiffW:    frameW,
		ScrollX:  max(0, screenW-1),
	}
}

func formatCompactDuration(d time.Duration) string {
	secs := int(d.Seconds())
	if secs < 1 {
		return ""
	}
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	if mins < 60 {
		return fmt.Sprintf("%dm%02ds", mins, secs%60)
	}
	return fmt.Sprintf("%dh%02dm", mins/60, mins%60)
}

func formatCompactTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func isRecommendedOption(opt string) bool {
	return i18n.IsRecommendedOption(opt)
}

func cleanInline(s string) string {
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(s, "\r\n", " ")
	}
	if strings.IndexByte(s, '\n') >= 0 {
		s = strings.ReplaceAll(s, "\n", " ")
	}
	if strings.IndexByte(s, '\t') >= 0 {
		s = strings.ReplaceAll(s, "\t", "  ")
	}
	return strings.TrimSpace(s)
}
