package agentkit

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
)

// RawStep is a domain-agnostic intermediate assistant step fed into DistillTurnSteps.
// Applications map their own persisted messages/tools into RawStep slices so any
// Go coding agent built on pkg/tui/agentkit inherits Chronicle Tape's single-stage
// choreography automatically.
type RawStep struct {
	ID                  string
	Seq                 int64
	Reasoning           string
	ReasoningDurationMs int64
	Calls               []ToolCall
	Subagents           []SubagentInfo
	InlineDiffs         []diffview.Diff
	DiffIDs             []string
	Text                string
}

// DistillResult returns the distilled Chronicle blocks for one user turn along
// with cumulative turn telemetry for the active in-flight turn.
type DistillResult struct {
	Blocks         []Block
	FirstByID      map[int64]string // maps RawStep.Seq -> first emitted Block.ID (for Ctrl+F search jumps)
	LiveBeat       WorkBeatSummary  // cumulative counters for the active in-flight turn
	LiveToolIdx    int              // index in Blocks of the latest running/pending standalone tool, or -1
	LiveToolCallID string           // Call.ID of the live tool at LiveToolIdx
}

const maxStandaloneCmdBurst = 3

type cmdRunEntry struct {
	stepID    string
	seq       int64
	call      ToolCall
	reasoning string
}

// DistillTurnSteps converts a turn's raw chronological assistant steps into
// Chronicle Tape's single-stage choreography:
//   - Running & pending tools stay in-place in chronological order (zero split-brain).
//   - Typed read-only exploration (CatRead/CatSearch/CatList):
//       1 call  -> concrete 1-line BlockToolGroup (◇ Read / List / Search ...)
//       2+ calls -> clue-rich BlockWorkBeat (◇ Explored diff.go, term.go · read 2 · search 1)
//   - Shell commands (CatCommand): standalone milestones with 1–3 line ⎿ outcome echo;
//     bursts exceeding 3 consecutive non-failing commands fold earlier (N-2) commands into
//     one expandable BlockWorkBeat ("N earlier commands") while keeping the latest 2 visible.
//   - File edits/creations (CatEdit), subagents, and unresolved failures always surface
//     chronologically with paired inline diffs.
//   - Thinking blocks preserve a light, clickable 1-line anchor (◇ Thought) right before
//     assistant prose without repeating thought→tool→thought→tool clutter across recon steps.
func DistillTurnSteps(steps []RawStep, activeTodoTitle string, reg *toolrender.Registry, _ bool) DistillResult {
	if reg == nil {
		reg = toolrender.NewDefaultRegistry()
	}
	res := DistillResult{
		FirstByID:   make(map[int64]string, len(steps)),
		LiveToolIdx: -1,
	}
	if len(steps) == 0 {
		return res
	}

	recordSeq := func(seq int64, id string) {
		if seq > 0 {
			if _, ok := res.FirstByID[seq]; !ok {
				res.FirstByID[seq] = id
			}
		}
	}

	// Pre-scan to detect which failed tool calls are recovered by a later succeeding
	// call before the next assistant prose (or end of turn). Unresolved failures always
	// stay prominently open with red ✕; recovered failures inside long command bursts
	// fold cleanly with a "recovered" tally.
	recoveredCall := make(map[string]bool)
	for i := range steps {
		if strings.TrimSpace(steps[i].Text) != "" {
			continue
		}
		for _, c := range steps[i].Calls {
			if !isToolFailedState(c.State) {
				continue
			}
			for j := i + 1; j < len(steps); j++ {
				if hasSucceededCall(steps[j].Calls) {
					recoveredCall[c.ID] = true
					break
				}
				if strings.TrimSpace(steps[j].Text) != "" {
					break
				}
			}
		}
	}

	var (
		openExplore     *WorkBeatSummary
		openExploreID   string
		openExploreSeqs []int64
		seenReadFiles   map[string]bool
		fallbackTargets []string
		seenFallback    map[string]bool

		cmdRun []cmdRunEntry

		pendingReasoning     string
		pendingReasonDurMs   int64
		pendingReasonSeq     int64
		pendingReasonStepID  string
		pendingReasonIsMeta  bool
	)

	appendPendingReasoning := func(s string, durMs int64, seq int64, stepID string, fromMeta bool) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if pendingReasoning == "" {
			pendingReasoning = s
			pendingReasonSeq = seq
			pendingReasonStepID = stepID
			pendingReasonIsMeta = fromMeta
		} else {
			pendingReasoning += "\n\n" + s
			pendingReasonIsMeta = pendingReasonIsMeta && fromMeta
		}
		if durMs > 0 {
			pendingReasonDurMs += durMs
		}
	}
	clearPendingReasoning := func() {
		pendingReasoning = ""
		pendingReasonDurMs = 0
		pendingReasonSeq = 0
		pendingReasonStepID = ""
		pendingReasonIsMeta = false
	}
	takeReasoningForProse := func(stepReason string, stepDurMs int64, seq int64, stepID string) (string, int64) {
		appendPendingReasoning(stepReason, stepDurMs, seq, stepID, false)
		out, dur := pendingReasoning, pendingReasonDurMs
		clearPendingReasoning()
		return out, dur
	}
	// takeReasoningForAction enforces strict per-step causal ownership: a tool/edit
	// step carries its own reasoning and never gets cross-contaminated with an earlier
	// todo/ask_user planning step's thoughts.
	takeReasoningForAction := func(stepReason string, stepDurMs int64) (string, int64) {
		sr := strings.TrimSpace(stepReason)
		if sr != "" {
			clearPendingReasoning()
			return sr, stepDurMs
		}
		if pendingReasoning != "" && !pendingReasonIsMeta {
			out, dur := pendingReasoning, pendingReasonDurMs
			clearPendingReasoning()
			return out, dur
		}
		clearPendingReasoning()
		return "", 0
	}

	ensureExplore := func(step RawStep) *WorkBeatSummary {
		if openExplore == nil {
			openExplore = &WorkBeatSummary{
				Kind:  "explore",
				Title: strings.TrimSpace(activeTodoTitle),
			}
			openExploreID = fmt.Sprintf("beat:%s", step.ID)
			openExploreSeqs = openExploreSeqs[:0]
			seenReadFiles = make(map[string]bool, 4)
			fallbackTargets = fallbackTargets[:0]
			seenFallback = make(map[string]bool, 4)
		}
		openExploreSeqs = append(openExploreSeqs, step.Seq)
		return openExplore
	}

	exploreTotalCalls := func(b *WorkBeatSummary) int {
		if b == nil {
			return 0
		}
		n := 0
		for _, st := range b.Steps {
			n += len(st.Calls)
		}
		return n
	}

	addExploreTarget := func(target *WorkBeatSummary, c ToolCall) {
		switch reg.Lookup(c.Name).Category() {
		case toolrender.CatRead:
			if p, _ := c.Args["path"].(string); p != "" {
				name := shortBeatFile(p)
				if name != "" && !seenReadFiles[name] && len(target.SampleFiles) < 3 {
					seenReadFiles[name] = true
					target.SampleFiles = append(target.SampleFiles, name)
				}
			}
		case toolrender.CatSearch:
			tok := shortSearchTarget(c.Args)
			if tok != "" && !seenFallback[tok] && len(fallbackTargets) < 3 {
				seenFallback[tok] = true
				fallbackTargets = append(fallbackTargets, tok)
			}
		case toolrender.CatList:
			tok := shortListTarget(c.Args)
			if tok != "" && !seenFallback[tok] && len(fallbackTargets) < 3 {
				seenFallback[tok] = true
				fallbackTargets = append(fallbackTargets, tok)
			}
		}
	}

	tallyExploreCall := func(target *WorkBeatSummary, c ToolCall) {
		target.TotalMs += c.DurationMs
		switch reg.Lookup(c.Name).Category() {
		case toolrender.CatRead:
			target.Reads++
		case toolrender.CatSearch:
			target.Searches++
		case toolrender.CatList:
			target.Lists++
		}
		addExploreTarget(target, c)
		if c.State == "running" || c.State == "pending" {
			cc := c
			target.ActiveCall = &cc
		}
		if isToolFailedState(c.State) {
			if recoveredCall[c.ID] {
				target.RecoveredErrors++
			} else {
				target.HasUnresolvedError = true
			}
		}
	}

	emitToolBlock := func(id string, seq int64, call ToolCall, reason string) {
		idx := len(res.Blocks)
		res.Blocks = append(res.Blocks, Block{
			ID:        id,
			Kind:      BlockToolGroup,
			Calls:     []ToolCall{call},
			Reasoning: reason,
		})
		recordSeq(seq, id)
		if call.State == "running" || call.State == "pending" {
			res.LiveToolIdx = idx
			res.LiveToolCallID = call.ID
		}
	}

	flushExplore := func() {
		if openExplore == nil {
			return
		}
		// Fill any remaining SampleFiles slots from search/list targets when reads < 2.
		for _, fb := range fallbackTargets {
			if len(openExplore.SampleFiles) >= 3 {
				break
			}
			if !seenReadFiles[fb] {
				seenReadFiles[fb] = true
				openExplore.SampleFiles = append(openExplore.SampleFiles, fb)
			}
		}

		total := exploreTotalCalls(openExplore)
		if total == 1 {
			// Single read-only call: promote to concrete 1-line item (◇ Read diff.go)
			// instead of anonymizing to "Explored · read 1".
			var only ToolCall
			var reasons []string
			for _, st := range openExplore.Steps {
				if rs := strings.TrimSpace(st.Reasoning); rs != "" {
					reasons = append(reasons, rs)
				}
				if len(st.Calls) == 1 {
					only = st.Calls[0]
				}
			}
			id := openExploreID
			if only.ID != "" {
				id = fmt.Sprintf("tool:%s", only.ID)
			}
			seq := int64(0)
			if len(openExploreSeqs) > 0 {
				seq = openExploreSeqs[0]
			}
			emitToolBlock(id, seq, only, strings.Join(reasons, "\n\n"))
			for _, s := range openExploreSeqs {
				recordSeq(s, id)
			}
		} else if total >= 2 {
			b := openExplore
			id := openExploreID
			res.Blocks = append(res.Blocks, Block{
				ID:   id,
				Kind: BlockWorkBeat,
				Beat: b,
			})
			for _, s := range openExploreSeqs {
				recordSeq(s, id)
			}
		}
		openExplore = nil
		openExploreID = ""
		openExploreSeqs = nil
		fallbackTargets = nil
	}

	flushCmdRun := func() {
		if len(cmdRun) == 0 {
			return
		}
		emitStandalone := func(e cmdRunEntry) {
			id := fmt.Sprintf("tool:%s", e.call.ID)
			if e.call.ID == "" {
				id = fmt.Sprintf("seq:%d:cmd", e.seq)
			}
			emitToolBlock(id, e.seq, e.call, e.reasoning)
		}
		if len(cmdRun) <= maxStandaloneCmdBurst {
			for _, e := range cmdRun {
				emitStandalone(e)
			}
			cmdRun = cmdRun[:0]
			return
		}
		// Anti-flood guard: fold older settled commands (0 .. len-3) into one expandable
		// beat ("N earlier commands") while keeping the latest 2 standalone and visible.
		split := len(cmdRun) - 2
		// Never fold an actively running/pending command into an earlier-commands beat.
		for split > 0 && (cmdRun[split-1].call.State == "running" || cmdRun[split-1].call.State == "pending") {
			split--
		}
		if split <= 1 {
			for _, e := range cmdRun {
				emitStandalone(e)
			}
			cmdRun = cmdRun[:0]
			return
		}
		earlier := cmdRun[:split]
		recent := cmdRun[split:]

		beat := &WorkBeatSummary{Kind: "commands"}
		beatID := fmt.Sprintf("beat:cmds:%s", earlier[0].stepID)
		for _, e := range earlier {
			beat.Commands++
			beat.TotalMs += e.call.DurationMs
			if isToolFailedState(e.call.State) {
				if recoveredCall[e.call.ID] {
					beat.RecoveredErrors++
				} else {
					beat.HasUnresolvedError = true
				}
			}
			beat.Steps = append(beat.Steps, BeatStep{
				Reasoning:  e.reasoning,
				Calls:      []ToolCall{e.call},
				DurationMs: e.call.DurationMs,
			})
			recordSeq(e.seq, beatID)
		}
		res.Blocks = append(res.Blocks, Block{
			ID:   beatID,
			Kind: BlockWorkBeat,
			Beat: beat,
		})
		for _, e := range recent {
			emitStandalone(e)
		}
		cmdRun = cmdRun[:0]
	}

	flushAll := func() {
		flushExplore()
		flushCmdRun()
	}

	for _, step := range steps {
		reason := strings.TrimSpace(step.Reasoning)
		reasonDur := step.ReasoningDurationMs
		prose := strings.TrimSpace(step.Text)

		// Enrich Outcome Echo + concise 1–3 line OutcomeLines on every settled call.
		enriched := make([]ToolCall, len(step.Calls))
		for i, c := range step.Calls {
			if c.State == "completed" || isToolFailedState(c.State) {
				info := c.ToCallInfo()
				if c.Outcome == "" {
					c.Outcome = reg.OutcomeEcho(info)
				}
				if len(c.OutcomeLines) == 0 {
					c.OutcomeLines, c.OmittedLines = reg.OutcomeEchoLines(info, 3)
				}
				tallyLiveOnly(&res.LiveBeat, c, reg, recoveredCall[c.ID])
			}
			enriched[i] = c
		}

		// True causal order: when an assistant message contains BOTH prose and tool calls,
		// the model spoke BEFORE invoking those calls. Emit prose (preceded by a light,
		// clickable 1-line ◇ Thought anchor whenever reasoning exists) before its tool calls.
		if prose != "" {
			flushAll()
			if rText, rDur := takeReasoningForProse(reason, reasonDur, step.Seq, step.ID); rText != "" {
				tid := fmt.Sprintf("seq:%d:thought", step.Seq)
				res.Blocks = append(res.Blocks, Block{
					ID:         tid,
					Kind:       BlockReasoning,
					Text:       rText,
					DurationMs: rDur,
				})
				recordSeq(step.Seq, tid)
			}
			reason = ""
			reasonDur = 0
			id := fmt.Sprintf("seq:%d:text", step.Seq)
			res.Blocks = append(res.Blocks, Block{
				ID:   id,
				Kind: BlockAssistant,
				Text: prose,
			})
			recordSeq(step.Seq, id)
		}

		emittedDiff := make([]bool, len(step.InlineDiffs))
		var stepExploreCalls []ToolCall
		var stepExploreDur int64
		flushStepExploreCalls := func() {
			if len(stepExploreCalls) == 0 {
				return
			}
			beat := ensureExplore(step)
			for _, ec := range stepExploreCalls {
				tallyExploreCall(beat, ec)
			}
			rText, _ := takeReasoningForAction(reason, reasonDur)
			beat.Steps = append(beat.Steps, BeatStep{
				Reasoning:  rText,
				Calls:      stepExploreCalls,
				DurationMs: stepExploreDur,
			})
			reason = ""
			reasonDur = 0
			stepExploreCalls = nil
			stepExploreDur = 0
		}

		for idx, c := range enriched {
			// Pure UI-meta calls render via dedicated TodoStrip / QuestionWizard.
			if c.Name == "todo" || c.Name == "ask_user" {
				continue
			}

			cat := reg.Lookup(c.Name).Category()
			isUnresolvedFail := isToolFailedState(c.State) && !recoveredCall[c.ID]
			isReadOnly := cat == toolrender.CatRead || cat == toolrender.CatSearch || cat == toolrender.CatList

			// 1. Typed read-only exploration (read / search / list) folds cleanly.
			if isReadOnly && !isUnresolvedFail {
				flushCmdRun()
				stepExploreCalls = append(stepExploreCalls, c)
				stepExploreDur += c.DurationMs
				continue
			}

			// 2. Shell commands stay standalone (with >3 consecutive anti-flood guard).
			if cat == toolrender.CatCommand && !isUnresolvedFail {
				flushStepExploreCalls()
				flushExplore()
				rText, _ := takeReasoningForAction(reason, reasonDur)
				reason = ""
				reasonDur = 0
				cmdRun = append(cmdRun, cmdRunEntry{
					stepID:    step.ID,
					seq:       step.Seq,
					call:      c,
					reasoning: rText,
				})
				continue
			}

			// 3. Hard milestones: edits/creations, unresolved failures, and other/MCP tools.
			flushStepExploreCalls()
			flushAll()

			// Check if this edit/create/patch call has one or more paired inline diffs;
			// if so, unify the milestone and its diff(s) into cohesive Diff Cards.
			var paired []int
			if c.ID != "" {
				for di := range step.InlineDiffs {
					if !emittedDiff[di] && di < len(step.DiffIDs) && step.DiffIDs[di] == c.ID {
						paired = append(paired, di)
					}
				}
			}

			rText, _ := takeReasoningForAction(reason, reasonDur)
			reason = ""
			reasonDur = 0

			if len(paired) > 0 {
				for pi, di := range paired {
					emittedDiff[di] = true
					d := step.InlineDiffs[di]
					did := fmt.Sprintf("seq:%d:diff:%s", step.Seq, step.DiffIDs[di])
					if pi > 0 {
						did = fmt.Sprintf("%s:%d", did, pi)
					}
					blkReason := ""
					var blkDur int64
					if pi == 0 {
						blkReason = rText
						blkDur = c.DurationMs
					}
					res.Blocks = append(res.Blocks, Block{
						ID:         did,
						Kind:       BlockDiff,
						Calls:      []ToolCall{c},
						Reasoning:  blkReason,
						DurationMs: blkDur,
						Diff:       &d,
					})
					recordSeq(step.Seq, did)
				}
				continue
			}

			id := fmt.Sprintf("seq:%d:tools", step.Seq)
			if len(enriched) > 1 {
				if c.ID != "" {
					id = fmt.Sprintf("seq:%d:tool:%s", step.Seq, c.ID)
				} else {
					id = fmt.Sprintf("seq:%d:tool:%d", step.Seq, idx)
				}
			}
			emitToolBlock(id, step.Seq, c, rText)
		}
		flushStepExploreCalls()

		if len(step.Subagents) > 0 {
			flushAll()
			id := fmt.Sprintf("seq:%d:subagents", step.Seq)
			rText, _ := takeReasoningForAction(reason, reasonDur)
			reason = ""
			reasonDur = 0
			res.Blocks = append(res.Blocks, Block{
				ID:        id,
				Kind:      BlockSubagentTree,
				Subagents: step.Subagents,
				Reasoning: rText,
			})
			recordSeq(step.Seq, id)
		}
		for i := range step.InlineDiffs {
			if emittedDiff[i] {
				continue
			}
			flushAll()
			d := step.InlineDiffs[i]
			diffID := fmt.Sprintf("%d", i)
			if i < len(step.DiffIDs) && step.DiffIDs[i] != "" {
				diffID = step.DiffIDs[i]
			}
			id := fmt.Sprintf("seq:%d:diff:%s", step.Seq, diffID)
			res.Blocks = append(res.Blocks, Block{
				ID:   id,
				Kind: BlockDiff,
				Diff: &d,
			})
			recordSeq(step.Seq, id)
		}

		if reason != "" {
			fromMeta := len(enriched) > 0
			for _, c := range enriched {
				if c.Name != "todo" && c.Name != "ask_user" {
					fromMeta = false
					break
				}
			}
			appendPendingReasoning(reason, reasonDur, step.Seq, step.ID, fromMeta)
		}
	}

	flushAll()

	// Preserve any trailing pure reasoning (e.g. a turn cancelled mid-thought) as a
	// quiet clickable 1-line ◇ Thought anchor so thinking is never silently discarded.
	if pendingReasoning != "" {
		id := fmt.Sprintf("seq:%d:thought", pendingReasonSeq)
		if pendingReasonSeq == 0 && pendingReasonStepID != "" {
			id = fmt.Sprintf("thought:%s", pendingReasonStepID)
		}
		res.Blocks = append(res.Blocks, Block{
			ID:         id,
			Kind:       BlockReasoning,
			Text:       pendingReasoning,
			DurationMs: pendingReasonDurMs,
		})
		recordSeq(pendingReasonSeq, id)
	}
	return res
}

func hasSucceededCall(calls []ToolCall) bool {
	for _, c := range calls {
		if c.State == "completed" {
			return true
		}
	}
	return false
}

func tallyLiveOnly(target *WorkBeatSummary, c ToolCall, reg *toolrender.Registry, recovered bool) {
	if c.Name == "todo" || c.Name == "ask_user" {
		return
	}
	target.TotalMs += c.DurationMs
	switch reg.Lookup(c.Name).Category() {
	case toolrender.CatRead:
		target.Reads++
	case toolrender.CatSearch:
		target.Searches++
	case toolrender.CatList:
		target.Lists++
	case toolrender.CatEdit:
		target.Edits++
	case toolrender.CatCommand:
		target.Commands++
	case toolrender.CatSubagent:
		target.Subagents++
	default:
		target.Other++
	}
	if isToolFailedState(c.State) && recovered {
		target.RecoveredErrors++
	}
}

func shortSearchTarget(args map[string]any) string {
	for _, k := range []string{"pattern", "query", "glob"} {
		if s, _ := args[k].(string); strings.TrimSpace(s) != "" {
			s = strings.TrimSpace(s)
			rs := []rune(s)
			if len(rs) > 18 {
				s = string(rs[:17]) + "…"
			}
			return `"` + s + `"`
		}
	}
	if p, _ := args["path"].(string); strings.TrimSpace(p) != "" {
		return shortBeatFile(p)
	}
	return ""
}

func shortListTarget(args map[string]any) string {
	for _, k := range []string{"path", "dir", "directory"} {
		if p, _ := args[k].(string); strings.TrimSpace(p) != "" {
			p = strings.TrimSpace(p)
			if p == "." || p == "./" {
				return "."
			}
			p = strings.TrimSuffix(p, "/")
			if len([]rune(p)) <= 20 {
				return p + "/"
			}
			return shortBeatFile(p) + "/"
		}
	}
	return ""
}
