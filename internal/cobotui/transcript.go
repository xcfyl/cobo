package cobotui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

type streamingTranscript struct {
	start        int
	count        int
	blocks       [2]agentkit.Block
	partial      app.Partial
	pulseElapsed int64
	undo         []agentkit.Block
}

func (r *Root) syncTranscript(rebuild bool, now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	var partial app.Partial
	var metaVer uint64
	var ar *app.Run
	if r.state != nil && r.state.Loaded {
		partial = r.state.Snap.Partial
		metaVer = r.state.MetaVersion
		ar = r.state.ActiveRun()
	}
	runActive := ar != nil && ar.State != "waiting"

	// Track live thinking duration for calm "◇ Thought · 2.4s" labels.
	if runActive {
		if strings.TrimSpace(partial.Reasoning) != "" {
			if r.thoughtStart.IsZero() || r.thoughtRunID != partial.RunID {
				r.thoughtStart = now
				r.thoughtRunID = partial.RunID
				r.thoughtFrozenMs = 0
			}
			if strings.TrimSpace(partial.Text) != "" && r.thoughtFrozenMs == 0 {
				r.thoughtFrozenMs = max(int64(1), now.Sub(r.thoughtStart).Milliseconds())
			}
		} else if rebuild && !r.thoughtStart.IsZero() && r.state != nil {
			// Freeze measured thinking duration onto the newly committed assistant message.
			for i := len(r.state.Snap.Messages) - 1; i >= 0; i-- {
				m := r.state.Snap.Messages[i]
				if m.Role == "assistant" {
					if strings.TrimSpace(m.Reasoning) != "" && r.thoughtDurBySeq[m.Seq] == 0 {
						dur := r.thoughtFrozenMs
						if dur <= 0 {
							dur = now.Sub(r.thoughtStart).Milliseconds()
						}
						if dur > 0 {
							r.thoughtDurBySeq[m.Seq] = dur
						}
					}
					break
				}
				if m.Role == "user" {
					break
				}
			}
			r.thoughtStart = time.Time{}
			r.thoughtRunID = ""
			r.thoughtFrozenMs = 0
		}
	} else {
		r.thoughtStart = time.Time{}
		r.thoughtRunID = ""
		r.thoughtFrozenMs = 0
	}

	// Fast O(log N) in-place update for live tool stdout preview chunks without
	// rebuilding the transcript Version or reallocating the backing block slice.
	if !rebuild && r.liveToolIdx >= 0 && r.liveToolCallID != "" && metaVer != r.lastToolPreviewVer {
		r.lastToolPreviewVer = metaVer
		r.syncLiveToolPreview()
	}

	pulseElapsedMs := r.runElapsed(now).Truncate(time.Second).Milliseconds()
	thoughtDurMs := r.thoughtFrozenMs
	if thoughtDurMs <= 0 && !r.thoughtStart.IsZero() {
		thoughtDurMs = now.Sub(r.thoughtStart).Truncate(time.Second).Milliseconds()
	}

	stream := &r.streaming
	if !rebuild &&
		stream.partial.RunID == partial.RunID &&
		stream.partial.Text == partial.Text &&
		stream.partial.Reasoning == partial.Reasoning &&
		stream.partial.Phase == partial.Phase &&
		stream.partial.Attempt == partial.Attempt &&
		stream.pulseElapsed == pulseElapsedMs {
		stream.partial = partial
		return
	}

	var blocks [2]agentkit.Block
	switch {
	case rebuild:
		history, liveBeat, activeBeatID, liveToolIdx, liveToolCallID := projectBlocksWithBeat(
			r.state, r.connState, r.connErr, r.blockBySeq, r.tools, r.thoughtDurBySeq,
		)
		r.liveBeat = liveBeat
		r.activeBeatID = activeBeatID
		r.liveToolIdx = liveToolIdx
		r.liveToolCallID = liveToolCallID
		r.lastToolPreviewVer = metaVer
		stream.start = len(history)
		stream.undo = projectRewindNoticesLoc(r.locale, r.state)
		live := appendStreamingBlocks(blocks[:0], r.state, r.locale, len(history) > 0, pulseElapsedMs, thoughtDurMs)
		history = append(history, live...)
		r.shell.SyncTranscript(append(history, stream.undo...))
		stream.count, stream.blocks, stream.partial, stream.pulseElapsed = len(live), blocks, partial, pulseElapsedMs
	default:
		live := appendStreamingBlocks(blocks[:0], r.state, r.locale, stream.start > 0, pulseElapsedMs, thoughtDurMs)
		if len(live) != stream.count {
			if len(stream.undo) > 0 {
				r.shell.ReplaceTranscriptTail(stream.start, slices.Concat(live, stream.undo)...)
			} else {
				r.shell.ReplaceTranscriptTail(stream.start, live...)
			}
		} else {
			for i, block := range live {
				old := stream.blocks[i]
				if old.ID != block.ID || old.Text != block.Text || old.Title != block.Title ||
					old.Streaming != block.Streaming || old.DurationMs != block.DurationMs {
					r.shell.Transcript().UpdateBlock(stream.start+i, block)
				}
			}
		}
		stream.count, stream.blocks, stream.partial, stream.pulseElapsed = len(live), blocks, partial, pulseElapsedMs
	}
}

func (r *Root) syncLiveToolPreview() {
	if r.state == nil || r.liveToolIdx < 0 || r.liveToolCallID == "" {
		return
	}
	blks := r.shell.Transcript().Blocks()
	if r.liveToolIdx >= len(blks) {
		return
	}
	b := blks[r.liveToolIdx]
	if b.Kind != agentkit.BlockToolGroup || len(b.Calls) != 1 || b.Calls[0].ID != r.liveToolCallID {
		return
	}
	for i := len(r.state.Snap.Tools) - 1; i >= 0; i-- {
		rec := &r.state.Snap.Tools[i]
		if rec.ID != r.liveToolCallID {
			continue
		}
		preview := previewTailLines(rec.Preview, 3)
		if slices.Equal(b.Calls[0].Preview, preview) {
			return
		}
		calls := append([]agentkit.ToolCall(nil), b.Calls...)
		calls[0].Preview = preview
		b.Calls = calls
		r.shell.Transcript().UpdateBlock(r.liveToolIdx, b)
		return
	}
}

// projectBlocks maps Cobo's hydrated SessionState into distilled Chronicle Tape
// agentkit.Block entries rendered lazily by TranscriptView's Fenwick-tree VirtualList.
// When blockBySeq is non-nil, it records each message Seq's first block ID for Ctrl+F search jumps.
func projectBlocks(s *SessionState, connState, connErr string, blockBySeq map[int64]string) []agentkit.Block {
	blocks, _, _, _, _ := projectBlocksWithBeat(s, connState, connErr, blockBySeq, toolrender.NewLocalizedRegistry(i18n.EnUS), nil)
	return blocks
}

func projectBlocksWithBeat(
	s *SessionState, connState, connErr string, blockBySeq map[int64]string, reg *toolrender.Registry, thoughtDurs map[int64]int64,
) ([]agentkit.Block, agentkit.WorkBeatSummary, string, int, string) {
	if blockBySeq != nil {
		clear(blockBySeq)
	}
	if reg == nil {
		reg = toolrender.NewLocalizedRegistry(i18n.EnUS)
	}
	loc := reg.Locale()
	if s == nil || !s.Loaded {
		if connState == "error" && connErr != "" {
			return []agentkit.Block{{
				ID:   "conn:error",
				Kind: agentkit.BlockNotice,
				Text: trLoc(loc, "Cannot connect to cobod: ", "无法连接 cobod：") + CleanText(connErr),
				Tone: widget.ToneDanger,
			}}, agentkit.WorkBeatSummary{}, "", -1, ""
		}
		return nil, agentkit.WorkBeatSummary{}, "", -1, ""
	}

	var blocks []agentkit.Block
	if connState == "error" && connErr != "" {
		blocks = append(blocks, agentkit.Block{
			ID:   "conn:error",
			Kind: agentkit.BlockNotice,
			Text: trLoc(loc, "Disconnected: ", "连接断开：") + CleanText(connErr),
			Tone: widget.ToneDanger,
		})
	} else if connState == "reconnecting" {
		blocks = append(blocks, agentkit.Block{
			ID:   "conn:reconnecting",
			Kind: agentkit.BlockNotice,
			Text: trLoc(loc, "Reconnecting to cobod…", "正在重连 cobod…"),
			Tone: widget.ToneWarning,
		})
	}

	toolResults := s.ToolResultMap()
	tools := make(map[string]*app.ToolRecord, len(s.Snap.Tools))
	for i := range s.Snap.Tools {
		record := &s.Snap.Tools[i]
		tools[record.ID] = record
	}
	compactAfter := make(map[int64]app.Compaction, len(s.Snap.Compactions))
	for _, cp := range s.Snap.Compactions {
		compactAfter[cp.Through] = cp
	}
	undoBySeq := make(map[int64]app.RewindCheckpoint, len(s.Snap.Checkpoints))
	for _, u := range s.Snap.Checkpoints {
		if u.Seq > 0 {
			undoBySeq[u.Seq] = u
		}
	}
	subByCall := make(map[string]app.SubagentEvent, len(s.Snap.Agents))
	for _, sa := range s.Snap.Agents {
		if sa.CallID != "" {
			subByCall[sa.CallID] = sa
		}
	}

	ar := s.ActiveRun()
	runActive := ar != nil && ar.State != "waiting"
	clearedThrough := s.Snap.ClearedThrough

	// Find index of the final user turn (after any /clear boundary) so live telemetry applies only to the tail turn.
	lastUserIdx := -1
	for i, m := range s.Snap.Messages {
		if m.Seq <= clearedThrough {
			continue
		}
		if m.Role == "user" {
			lastUserIdx = i
		}
	}

	recordSeq := func(seq int64, id string) {
		if blockBySeq != nil && seq > 0 {
			if _, exists := blockBySeq[seq]; !exists {
				blockBySeq[seq] = id
			}
		}
	}
	appendCompaction := func(seq int64) {
		if cp, ok := compactAfter[seq]; ok {
			blocks = append(blocks, agentkit.Block{
				ID:   fmt.Sprintf("compact:%d", cp.Through),
				Kind: agentkit.BlockNotice,
				Text: trLoc(loc, fmt.Sprintf("Context compacted · through #%d", cp.Through), fmt.Sprintf("上下文已压缩 · 至 #%d", cp.Through)),
				Tone: widget.ToneNeutral,
			})
		}
	}

	var (
		pendingSteps   []agentkit.RawStep
		pendingIsTail  bool
		liveBeat       agentkit.WorkBeatSummary
		activeBeatID   string
		liveToolIdx    = -1
		liveToolCallID string
	)

	flushTurnSteps := func() {
		if len(pendingSteps) == 0 {
			return
		}
		baseIdx := len(blocks)
		// Pass empty Todo title so exploration beats always display concrete filenames/targets
		// while the dedicated TodoStrip displays the Todo checklist cleanly.
		res := agentkit.DistillTurnSteps(pendingSteps, "", reg, pendingIsTail && runActive)
		blocks = append(blocks, res.Blocks...)
		for seq, id := range res.FirstByID {
			recordSeq(seq, id)
		}
		if res.LiveToolIdx >= 0 {
			liveToolIdx = baseIdx + res.LiveToolIdx
			liveToolCallID = res.LiveToolCallID
		}
		if pendingIsTail {
			liveBeat = res.LiveBeat
			for i := len(res.Blocks) - 1; i >= 0; i-- {
				if res.Blocks[i].Kind == agentkit.BlockWorkBeat {
					activeBeatID = res.Blocks[i].ID
					break
				}
			}
			if activeBeatID == "" && len(pendingSteps) > 0 {
				activeBeatID = fmt.Sprintf("beat:%s", pendingSteps[0].ID)
			}
		}
		pendingSteps = pendingSteps[:0]
	}

	turnNum := 0
	for idx, m := range s.Snap.Messages {
		if m.Seq <= clearedThrough {
			continue
		}
		switch m.Role {
		case "tool":
			if _, ok := compactAfter[m.Seq]; ok {
				flushTurnSteps()
				appendCompaction(m.Seq)
			}
			continue

		case "user":
			flushTurnSteps()
			turnNum++
			id := fmt.Sprintf("seq:%d:user", m.Seq)
			badge := ""
			if cp, ok := undoBySeq[m.Seq]; ok {
				badge = fmt.Sprintf("⟲ cp%d", cp.ID)
			}
			blocks = append(blocks, agentkit.Block{
				ID:    id,
				Kind:  agentkit.BlockUserTurn,
				Turn:  turnNum,
				Badge: badge,
				Text:  strings.TrimSpace(m.Text),
			})
			recordSeq(m.Seq, id)
			appendCompaction(m.Seq)

		case "assistant":
			pendingIsTail = idx > lastUserIdx
			var reasonDurMs int64
			if thoughtDurs != nil {
				reasonDurMs = thoughtDurs[m.Seq]
			}
			step := agentkit.RawStep{
				ID:                  fmt.Sprintf("seq:%d", m.Seq),
				Seq:                 m.Seq,
				Reasoning:           strings.TrimSpace(m.Reasoning),
				ReasoningDurationMs: reasonDurMs,
				Text:                strings.TrimSpace(m.Text),
			}
			for _, c := range m.Calls {
				rec := tools[c.ID]
				rawArgs := c.Args
				if rec != nil && len(rec.EffectiveArgs) != 0 {
					rawArgs = rec.EffectiveArgs
				}
				args := decodeArgs(rawArgs)
				res, hasToolResult := toolResults[c.ID]
				if c.Name == "run_subagent" {
					if sa, ok := subByCall[c.ID]; ok {
						step.Subagents = append(step.Subagents, projectSubagent(sa))
						continue
					}
					if !hasToolResult && runActive && pendingIsTail {
						role, _ := args["role"].(string)
						task, _ := args["task"].(string)
						if strings.TrimSpace(task) == "" {
							task, _ = args["prompt"].(string)
						}
						step.Subagents = append(step.Subagents, agentkit.SubagentInfo{
							ID:      c.ID,
							Role:    CleanText(role),
							State:   "running",
							Summary: CleanText(task),
						})
						continue
					}
				}
				st := "completed"
				var durMs int64
				var preview []string
				if rec != nil {
					if rec.State != "" {
						st = rec.State
					}
					if rec.Execution != nil {
						durMs = rec.Execution.DurationMs
					}
					if len(rec.Preview) > 0 {
						preview = previewTailLines(rec.Preview, 3)
					}
				} else if !hasToolResult && runActive && pendingIsTail {
					// Assistant message.added arrives one SSE frame before tool.pending/tool.started:
					// mark fresh in-flight calls "pending" immediately so edits/commands never
					// prematurely render as completed and bounce back to running 1ms later.
					st = "pending"
				}
				// Normalize terminal non-success tool states (argument validation "invalid",
				// policy/user "denied", "unknown") and any failed tool result into "failed"
				// so error cards always surface with coral Danger polarity and visible errors.
				switch st {
				case "invalid", "denied", "unknown":
					st = "failed"
				}
				if st != "running" && st != "pending" && st != "cancelled" && st != "not_started" && hasToolResult && res.Failed {
					st = "failed"
				}
				step.Calls = append(step.Calls, agentkit.ToolCall{
					ID:         c.ID,
					Name:       c.Name,
					Args:       args,
					Result:     res.Text,
					Preview:    preview,
					State:      st,
					DurationMs: durMs,
					SpillRef:   extractSpillName(res.Text),
				})
				if st == "completed" {
					for _, d := range buildEditDiffs(c.Name, args, res.Text) {
						step.InlineDiffs = append(step.InlineDiffs, d)
						step.DiffIDs = append(step.DiffIDs, c.ID)
					}
				}
			}
			pendingSteps = append(pendingSteps, step)
			if _, ok := compactAfter[m.Seq]; ok {
				flushTurnSteps()
				appendCompaction(m.Seq)
			}
		}
	}
	flushTurnSteps()
	return blocks, liveBeat, activeBeatID, liveToolIdx, liveToolCallID
}

func appendStreamingBlocks(
	blocks []agentkit.Block,
	s *SessionState,
	loc i18n.Bundle,
	hasHistory bool,
	pulseElapsedMs int64,
	thoughtDurMs int64,
) []agentkit.Block {
	if s == nil || !s.Loaded {
		return blocks
	}
	ar := s.ActiveRun()
	if ar == nil || ar.State == "waiting" {
		return blocks
	}
	partial := s.Snap.Partial
	runID := partial.RunID
	if runID == "" {
		runID = ar.ID
	}
	// When assistant prose is streaming: show a quiet 1-line ◇ Thought anchor above it
	// (if reasoning arrived) followed by the live streaming BlockAssistant — zero height jump.
	if text := strings.TrimSpace(partial.Text); text != "" {
		if reason := strings.TrimSpace(partial.Reasoning); reason != "" {
			blocks = append(blocks, agentkit.Block{
				ID:         "partial:thought:" + runID,
				Kind:       agentkit.BlockReasoning,
				Text:       reason,
				DurationMs: thoughtDurMs,
			})
		}
		blocks = append(blocks, agentkit.Block{
			ID:        "partial:text:" + runID,
			Kind:      agentkit.BlockAssistant,
			Text:      text,
			Streaming: true,
		})
		return blocks
	}

	// Persistent Monotonic Tail Heartbeat: keep ONE calm 2-row live pulse mounted at
	// the transcript tail for the entire active run (across reads, edits, shell commands,
	// and subagents alike) until prose begins streaming or the run settles — guaranteeing
	// zero -2/+2 unmount/remount vertical bounce under any tool sequence.
	if !hasHistory {
		return blocks
	}
	// Avoid flashing a 1ms ghost "Thinking…" after a final prose-only assistant message
	// commits right before run.completed arrives.
	if partial.Phase == "" && strings.TrimSpace(partial.Reasoning) == "" && len(s.Snap.Messages) > 0 {
		last := s.Snap.Messages[len(s.Snap.Messages)-1]
		if last.Role == "assistant" && len(last.Calls) == 0 && strings.TrimSpace(last.Text) != "" {
			return blocks
		}
	}
	var title string
	switch partial.Phase {
	case "compacting":
		title = loc.T(i18n.KeyWorkbenchCompacting)
	case "retrying":
		title = loc.T(i18n.KeyRetryingAttempt, "attempt", max(1, partial.Attempt))
	default:
		title = loc.T(i18n.KeyRequestingToken)
	}
	blocks = append(blocks, agentkit.Block{
		ID:        "partial:pulse:" + runID,
		Kind:      agentkit.BlockReasoning,
		Title:     title,
		Text:      strings.TrimSpace(partial.Reasoning),
		Streaming: true,
	})
	_ = pulseElapsedMs
	return blocks
}

func projectRewindNoticesLoc(loc i18n.Bundle, s *SessionState) []agentkit.Block {
	if s == nil || !s.Loaded || len(s.Rewound) == 0 {
		return nil
	}
	notices := make([]agentkit.Block, 0, len(s.Rewound))
	for i, u := range s.Rewound {
		notices = append(notices, agentkit.Block{
			ID:   fmt.Sprintf("rewind:%d:%d", u.Event, i),
			Kind: agentkit.BlockNotice,
			Text: "⟲ " + FormatRewindSummaryLoc(loc, u.Result),
			Tone: widget.ToneAccent,
		})
	}

	return notices
}

func projectSubagent(sa app.SubagentEvent) agentkit.SubagentInfo {
	st := "completed"
	switch sa.Phase {
	case "queued", "started", "running", "streaming", "tool":
		st = "running"
	case "failed", "error":
		st = "failed"
	case "cancelled", "interrupted":
		st = "cancelled"
	}
	summary := CleanText(sa.Summary)
	if summary == "" {
		summary = CleanText(sa.Task)
	}
	return agentkit.SubagentInfo{
		ID:      sa.ID,
		Role:    CleanText(sa.Role),
		Model:   CleanText(sa.Model),
		State:   st,
		Turn:    sa.Turn,
		Summary: summary,
	}
}

func buildEditDiff(toolName string, args map[string]any) *diffview.Diff {
	diffs := buildEditDiffs(toolName, args, "")
	if len(diffs) == 0 {
		return nil
	}
	return &diffs[0]
}

// buildEditDiffs constructs one or more structured diffview.Diff payloads for
// edit_file, write_file, and apply_patch (preferring real file line numbers from
// non-truncated unified diff tool output, with lossless fallback to tool args).
func buildEditDiffs(toolName string, args map[string]any, resultText string) []diffview.Diff {
	if toolName != "edit_file" && toolName != "write_file" && toolName != "apply_patch" {
		return nil
	}
	// Prefer real line-numbered unified diffs from tool output when complete (not truncated).
	if strings.Contains(resultText, "@@ ") &&
		!strings.Contains(resultText, "more diff lines omitted") &&
		!strings.Contains(resultText, "... (") {
		if parsed := diffview.ParseUnified(resultText); len(parsed) > 0 {
			var valid []diffview.Diff
			for _, d := range parsed {
				if d.Added > 0 || d.Removed > 0 {
					if d.Path == "" {
						if p, _ := args["path"].(string); strings.TrimSpace(p) != "" {
							d.Path = strings.TrimSpace(p)
						}
					}
					valid = append(valid, d)
				}
			}
			if len(valid) > 0 {
				return valid
			}
		}
	}

	switch toolName {
	case "edit_file":
		path, _ := args["path"].(string)
		if strings.TrimSpace(path) == "" {
			return nil
		}
		if rawEdits, _ := args["edits"].([]any); len(rawEdits) > 0 {
			merged := diffview.Diff{Path: path}
			for _, re := range rawEdits {
				em, ok := re.(map[string]any)
				if !ok {
					continue
				}
				oldS, _ := em["old"].(string)
				newS, _ := em["new"].(string)
				if oldS == "" && newS == "" {
					continue
				}
				hd := diffview.Compute(path, oldS, newS, false)
				merged.Added += hd.Added
				merged.Removed += hd.Removed
				merged.Hunks = append(merged.Hunks, hd.Hunks...)
			}
			if merged.Added > 0 || merged.Removed > 0 {
				return []diffview.Diff{merged}
			}
		}
		oldText, _ := args["old"].(string)
		if oldText == "" {
			oldText, _ = args["old_string"].(string)
		}
		newText, _ := args["new"].(string)
		if newText == "" {
			newText, _ = args["new_string"].(string)
		}
		create, _ := args["create"].(bool)
		if oldText != "" || newText != "" {
			return []diffview.Diff{diffview.Compute(path, oldText, newText, create)}
		}
		return nil

	case "write_file":
		path, _ := args["path"].(string)
		if strings.TrimSpace(path) == "" {
			return nil
		}
		content, _ := args["content"].(string)
		if content == "" {
			content, _ = args["new"].(string)
		}
		if content != "" {
			return []diffview.Diff{diffview.Compute(path, "", content, true)}
		}
		return nil

	case "apply_patch":
		if rawPatch, _ := args["patch"].(string); strings.TrimSpace(rawPatch) != "" {
			if parsed, err := workspace.ParseUnifiedPatch(rawPatch); err == nil && len(parsed) > 0 {
				return filePatchesToDiffs(parsed)
			}
		}
		rawFiles, _ := args["files"].([]any)
		if len(rawFiles) == 0 {
			return nil
		}
		var out []diffview.Diff
		for _, item := range rawFiles {
			fm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			path, _ := fm["path"].(string)
			if renameTo, _ := fm["renameTo"].(string); strings.TrimSpace(renameTo) != "" {
				path = renameTo
			}
			path = strings.TrimSpace(path)
			if path == "" {
				continue
			}
			if del, _ := fm["delete"].(bool); del {
				continue
			}
			create, _ := fm["create"].(bool)
			content, _ := fm["content"].(string)
			if content != "" {
				out = append(out, diffview.Compute(path, "", content, create || true))
				continue
			}
			rawHunks, _ := fm["hunks"].([]any)
			if len(rawHunks) == 0 {
				continue
			}
			merged := diffview.Diff{Path: path}
			for _, rh := range rawHunks {
				hm, ok := rh.(map[string]any)
				if !ok {
					continue
				}
				oldS, _ := hm["old"].(string)
				newS, _ := hm["new"].(string)
				if oldS == "" && newS == "" {
					continue
				}
				hd := diffview.Compute(path, oldS, newS, false)
				merged.Added += hd.Added
				merged.Removed += hd.Removed
				merged.Hunks = append(merged.Hunks, hd.Hunks...)
			}
			if merged.Added > 0 || merged.Removed > 0 {
				out = append(out, merged)
			}
		}
		return out
	}
	return nil
}

func filePatchesToDiffs(files []workspace.FilePatch) []diffview.Diff {
	var out []diffview.Diff
	for _, fp := range files {
		path := strings.TrimSpace(fp.Path)
		if strings.TrimSpace(fp.RenameTo) != "" {
			path = strings.TrimSpace(fp.RenameTo)
		}
		if path == "" || fp.Delete {
			continue
		}
		if fp.Content != "" {
			out = append(out, diffview.Compute(path, "", fp.Content, true))
			continue
		}
		if len(fp.Hunks) == 0 {
			continue
		}
		merged := diffview.Diff{Path: path}
		for _, h := range fp.Hunks {
			if h.Old == "" && h.New == "" {
				continue
			}
			hd := diffview.Compute(path, h.Old, h.New, false)
			merged.Added += hd.Added
			merged.Removed += hd.Removed
			merged.Hunks = append(merged.Hunks, hd.Hunks...)
		}
		if merged.Added > 0 || merged.Removed > 0 {
			out = append(out, merged)
		}
	}
	return out
}

func localizeApprovalReason(loc i18n.Bundle, reason string) string {
	clean := strings.TrimSpace(CleanText(reason))
	switch strings.ToLower(clean) {
	case "approval required by tool policy.", "approval required by tool policy":
		return trLoc(loc, "Tool policy requires confirmation", "安全策略要求确认此操作")
	case "write outside workspace requires approval.", "write outside workspace requires approval":
		return trLoc(loc, "Writing outside workspace requires approval", "工作区外写入需要确认")
	case "destructive action requires approval.", "destructive action requires approval":
		return trLoc(loc, "Destructive action requires confirmation", "高风险操作需要确认")
	default:
		return clean
	}
}

var enApprovalTools = toolrender.NewLocalizedRegistry(i18n.EnUS)

func projectApproval(appr *app.Approval, pendingCount int) *agentkit.ApprovalRequest {
	return projectApprovalLoc(i18n.EnUS, enApprovalTools, appr, pendingCount)
}

func projectApprovalLoc(loc i18n.Bundle, reg *toolrender.Registry, appr *app.Approval, pendingCount int) *agentkit.ApprovalRequest {
	if appr == nil || isQuestionApproval(appr) {
		return nil
	}
	if reg == nil {
		reg = toolrender.NewLocalizedRegistry(loc)
	}
	args := decodeArgs(appr.Args)
	actionTitle := reg.ApprovalHeadline(toolrender.CallInfo{Name: appr.Tool, Args: args})
	target := ""
	if p, _ := args["path"].(string); strings.TrimSpace(p) != "" {
		target = p
	} else if cmd, _ := args["command"].(string); strings.TrimSpace(cmd) != "" {
		target = "$ " + singleLineSnippet(CleanText(cmd), 260)
	} else if u, _ := args["url"].(string); strings.TrimSpace(u) != "" {
		target = singleLineSnippet(CleanText(u), 220)
	}
	headline := actionTitle
	if target != "" && !strings.Contains(headline, target) {
		if headline != "" {
			headline += " · " + target
		} else {
			headline = target
		}
	}
	if headline == "" {
		headline = appr.Tool
	}
	risk := widget.ToneWarning
	if appr.Tool == "shell" {
		risk = widget.ToneDanger
	}
	return &agentkit.ApprovalRequest{
		ID:            appr.ID,
		ToolName:      appr.Tool,
		Headline:      headline,
		Detail:        localizeApprovalReason(loc, appr.Reason),
		SuggestedRule: strings.TrimSpace(appr.SuggestedRule),
		AllowSession:  true,
		PendingCount:  pendingCount,
		Risk:          risk,
		Diff:          buildEditDiff(appr.Tool, args),
	}
}

func parseQuestionSet(appr *app.Approval) *agentkit.QuestionSet {
	return parseQuestionSetLoc(i18n.EnUS, appr)
}

func parseQuestionSetLoc(loc i18n.Bundle, appr *app.Approval) *agentkit.QuestionSet {
	if !isQuestionApproval(appr) {
		return nil
	}
	type rawQ struct {
		Question    string   `json:"question"`
		Options     []string `json:"options"`
		MultiSelect bool     `json:"multiSelect"`
		AllowCustom *bool    `json:"allowCustom"`
	}
	var doc struct {
		Questions []rawQ `json:"questions"`
	}
	if json.Unmarshal(appr.Args, &doc) != nil || len(doc.Questions) == 0 {
		doc.Questions = []rawQ{{
			Question: appr.Reason,
			Options:  []string{trLoc(loc, "Proceed with recommended approach", "采用推荐方案继续")},
		}}
	}
	if len(doc.Questions) > 4 {
		doc.Questions = doc.Questions[:4]
	}
	items := make([]agentkit.QuestionItem, len(doc.Questions))
	for i, q := range doc.Questions {
		allowCustom := q.AllowCustom == nil || *q.AllowCustom
		items[i] = agentkit.QuestionItem{
			Question:    q.Question,
			Options:     q.Options,
			MultiSelect: q.MultiSelect,
			AllowCustom: allowCustom,
		}
	}
	return &agentkit.QuestionSet{
		ID:    appr.ID,
		Items: items,
	}
}

func formatQuestionAnswers(qs *agentkit.QuestionSet, answers []string) string {
	if qs == nil || len(qs.Items) == 0 {
		return ""
	}
	if len(qs.Items) == 1 {
		if len(answers) > 0 {
			return strings.TrimSpace(answers[0])
		}
		return ""
	}
	var b strings.Builder
	for i, q := range qs.Items {
		ans := ""
		if i < len(answers) {
			ans = strings.TrimSpace(answers[i])
		}
		if ans == "" {
			ans = "(skipped)"
		}
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "Q%d: %s\nA%d: %s", i+1, strings.TrimSpace(q.Question), i+1, ans)
	}
	return b.String()
}

func shortHomePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(filepath.Separator)) {
			return "~" + p[len(home):]
		}
	}
	return p
}

func previewTailLines(chunks []agent.OutputChunk, limit int) []string {
	if limit <= 0 || len(chunks) == 0 {
		return nil
	}
	// Step 1: Trim trailing \r and \n across chunk boundaries without copying all chunks.
	endCi := len(chunks) - 1
	endBi := 0
	for endCi >= 0 {
		t := chunks[endCi].Text
		j := len(t)
		for j > 0 && (t[j-1] == '\n' || t[j-1] == '\r') {
			j--
		}
		if j > 0 {
			endBi = j
			break
		}
		endCi--
	}
	if endCi < 0 {
		return nil
	}

	// Step 2: Walk backwards to locate the start of the last `limit` lines.
	startCi, startBi := 0, 0
	newlines := 0
	found := false
	for ci := endCi; ci >= 0 && !found; ci-- {
		t := chunks[ci].Text
		hi := len(t)
		if ci == endCi {
			hi = endBi
		}
		for bi := hi - 1; bi >= 0; bi-- {
			if t[bi] == '\n' {
				newlines++
				if newlines == limit {
					startCi = ci
					startBi = bi + 1
					found = true
					break
				}
			}
		}
	}

	// Step 3: Slice or assemble only the tiny tail span.
	var raw string
	if startCi == endCi {
		raw = chunks[startCi].Text[startBi:endBi]
	} else {
		total := 0
		for ci := startCi; ci <= endCi; ci++ {
			lo, hi := 0, len(chunks[ci].Text)
			if ci == startCi {
				lo = startBi
			}
			if ci == endCi {
				hi = endBi
			}
			total += hi - lo
		}
		var sb strings.Builder
		sb.Grow(total)
		for ci := startCi; ci <= endCi; ci++ {
			lo, hi := 0, len(chunks[ci].Text)
			if ci == startCi {
				lo = startBi
			}
			if ci == endCi {
				hi = endBi
			}
			if lo < hi {
				sb.WriteString(chunks[ci].Text[lo:hi])
			}
		}
		raw = sb.String()
	}
	if strings.IndexByte(raw, '\r') >= 0 {
		raw = strings.ReplaceAll(raw, "\r\n", "\n")
	}

	out := make([]string, 0, limit)
	for {
		nl := strings.IndexByte(raw, '\n')
		if nl < 0 {
			out = append(out, CleanText(raw))
			break
		}
		out = append(out, CleanText(raw[:nl]))
		raw = raw[nl+1:]
	}
	return out
}

func singleLineSnippet(s string, maxChars int) string {
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(s, "\r\n", " ")
	}
	if strings.IndexByte(s, '\n') >= 0 {
		s = strings.ReplaceAll(s, "\n", " ")
	}
	s = strings.TrimSpace(s)
	rs := []rune(s)
	if maxChars > 1 && len(rs) > maxChars {
		return string(rs[:maxChars-1]) + "…"
	}
	return s
}

func subagentPhaseLoc(loc i18n.Bundle, phase string) string {
	switch phase {
	case "queued":
		return trLoc(loc, "queued", "排队")
	case "started", "running", "streaming", "tool":
		return trLoc(loc, "running", "运行中")
	case "completed":
		return trLoc(loc, "done", "完成")
	case "failed", "error":
		return trLoc(loc, "failed", "失败")
	case "cancelled", "interrupted":
		return trLoc(loc, "cancelled", "已取消")
	default:
		return CleanText(phase)
	}
}

func subagentPhaseZH(phase string) string { return subagentPhaseLoc(i18n.ZhCN, phase) }

func parseRunTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, lay := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if ts, err := time.Parse(lay, raw); err == nil {
			return ts
		}
	}
	return time.Time{}
}

func formatLocalTimestamp(raw string) string {
	return formatLocalTimestampLoc(i18n.EnUS, raw)
}

func formatLocalTimestampLoc(locB i18n.Bundle, raw string) string {
	ts := parseRunTimestamp(raw)
	if ts.IsZero() {
		return strings.TrimSpace(raw)
	}
	loc := ts.In(time.Local)
	now := time.Now().In(time.Local)
	age := now.Sub(loc)
	switch {
	case age >= 0 && age < time.Minute:
		return trLoc(locB, "just now", "刚刚")
	case age >= 0 && age < time.Hour:
		m := int(age.Minutes())
		return trLoc(locB, fmt.Sprintf("%dm ago", m), fmt.Sprintf("%d 分钟前", m))
	case loc.Year() == now.Year() && loc.YearDay() == now.YearDay():
		return trLoc(locB, "Today ", "今天 ") + loc.Format("15:04")
	case loc.Year() == now.Year():
		return loc.Format("01-02 15:04")
	default:
		return loc.Format("2006-01-02 15:04")
	}
}

func formatApprovalScope(scope string) string {
	return formatApprovalScopeLoc(i18n.EnUS, scope)
}

func formatApprovalScopeLoc(loc i18n.Bundle, scope string) string {
	switch scope {
	case "allow_once":
		return trLoc(loc, "once", "仅本次")
	case "allow_session":
		return trLoc(loc, "session", "本会话")
	case "allow_rule":
		return trLoc(loc, "rule", "永久规则")
	case "allow_always":
		return trLoc(loc, "always", "始终允许")
	default:
		return CleanText(scope)
	}
}

func localizeToolState(state string) string {
	return localizeToolStateLoc(i18n.EnUS, state)
}

func localizeToolStateLoc(loc i18n.Bundle, state string) string {
	switch state {
	case "completed":
		return trLoc(loc, "done", "已完成")
	case "failed":
		return trLoc(loc, "failed", "失败")
	case "running":
		return trLoc(loc, "running", "运行中")
	case "pending":
		return trLoc(loc, "pending", "等待中")
	case "denied":
		return trLoc(loc, "denied", "已拒绝")
	case "cancelled":
		return trLoc(loc, "cancelled", "已取消")
	default:
		return CleanText(state)
	}
}
