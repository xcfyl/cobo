package agentkit

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
)

// RawStep is a domain-agnostic intermediate assistant step fed into DistillTurnSteps.
// Applications map their own persisted messages/tools into RawStep slices so any
// Go coding agent built on pkg/tui/agentkit inherits Chronicle Tape's cross-step
// distillation and Evidence Pyramid automatically.
type RawStep struct {
	ID          string
	Seq         int64
	Reasoning   string
	Calls       []ToolCall
	Subagents   []SubagentInfo
	InlineDiffs []diffview.Diff
	DiffIDs     []string
	Text        string
}

// DistillResult returns the distilled Chronicle blocks for one user turn along
// with the live Workbench tally accumulated across the turn's in-flight sequence.
type DistillResult struct {
	Blocks    []Block
	FirstByID map[int64]string // maps RawStep.Seq -> first emitted Block.ID (for /find jumps)
	LiveBeat  WorkBeatSummary  // cumulative counters for the active in-flight turn
}

// DistillTurnSteps converts a turn's raw chronological assistant steps into
// Chronicle Tape's deterministic, zero-guesswork Evidence Pyramid:
//   - Tier 4: Assistant prose (BlockAssistant, with optional attached Reasoning for X-Ray)
//   - Tier 3: Hard milestones (file edits + inline diffs, subagent trees, unresolved errors,
//     and single standalone shell commands with factual ⎿ outcome echo)
//   - Tier 2: Honest cross-step WorkBeat folding consecutive intermediate reads, searches,
//     lists, commands, and recovered detours (never guessing whether shell commands are read-only)
//   - Tier 1: Raw CoT reasoning tucked inside beats/milestones/prose (revealed in Ctrl+R X-Ray)
func DistillTurnSteps(steps []RawStep, activeTodoTitle string, reg *toolrender.Registry, turnRunning bool) DistillResult {
	if reg == nil {
		reg = toolrender.NewDefaultRegistry()
	}
	res := DistillResult{
		FirstByID: make(map[int64]string, len(steps)),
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
	// call before the next assistant prose (or end of turn). Unresolved failures stay
	// prominently open at Tier 3; recovered detours fold quietly into the WorkBeat.
	recoveredCall := make(map[string]bool)
	for i := range steps {
		if strings.TrimSpace(steps[i].Text) != "" {
			continue
		}
		for _, c := range steps[i].Calls {
			if c.State != "failed" {
				continue
			}
			// Search forward until prose for a succeeding call that indicates recovery.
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
		openBeat     *WorkBeatSummary
		openBeatID   string
		openBeatSeqs []int64
		seenFiles    map[string]bool
	)

	ensureBeat := func(step RawStep) *WorkBeatSummary {
		if openBeat == nil {
			openBeat = &WorkBeatSummary{Title: strings.TrimSpace(activeTodoTitle)}
			openBeatID = fmt.Sprintf("beat:%s", step.ID)
			openBeatSeqs = openBeatSeqs[:0]
			seenFiles = make(map[string]bool, 4)
		}
		openBeatSeqs = append(openBeatSeqs, step.Seq)
		return openBeat
	}

	beatTotalCalls := func(b *WorkBeatSummary) int {
		if b == nil {
			return 0
		}
		n := 0
		for _, st := range b.Steps {
			n += len(st.Calls)
		}
		return n
	}

	beatHasCalls := func(b *WorkBeatSummary) bool {
		return beatTotalCalls(b) > 0
	}

	flushBeat := func() {
		if openBeat == nil {
			return
		}
		totalCalls := beatTotalCalls(openBeat)
		if totalCalls == 1 {
			// Single standalone command promotion: when a stretch contains exactly 1
			// shell command (e.g. a verification command after an edit, or a direct
			// user-requested command), surface it cleanly as a 1-line milestone with ⎿ echo.
			var only ToolCall
			var reasons []string
			for _, st := range openBeat.Steps {
				if rs := strings.TrimSpace(st.Reasoning); rs != "" {
					reasons = append(reasons, rs)
				}
				if len(st.Calls) == 1 {
					only = st.Calls[0]
				}
			}
			if reg.Lookup(only.Name).Category() == toolrender.CatCommand {
				id := openBeatID
				if only.ID != "" {
					id = fmt.Sprintf("tool:%s", only.ID)
				}
				res.Blocks = append(res.Blocks, Block{
					ID:        id,
					Kind:      BlockToolGroup,
					Calls:     []ToolCall{only},
					Reasoning: strings.Join(reasons, "\n\n"),
				})
				for _, seq := range openBeatSeqs {
					recordSeq(seq, id)
				}
				openBeat = nil
				openBeatID = ""
				openBeatSeqs = nil
				return
			}
		}
		if totalCalls > 0 {
			b := openBeat
			id := openBeatID
			res.Blocks = append(res.Blocks, Block{
				ID:   id,
				Kind: BlockWorkBeat,
				Beat: b,
			})
			for _, seq := range openBeatSeqs {
				recordSeq(seq, id)
			}
		}
		openBeat = nil
		openBeatID = ""
		openBeatSeqs = nil
	}

	var pendingReasoning string
	appendPendingReasoning := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if pendingReasoning == "" {
			pendingReasoning = s
		} else {
			pendingReasoning += "\n\n" + s
		}
	}
	takeReasoning := func(stepReason string) string {
		appendPendingReasoning(stepReason)
		out := pendingReasoning
		pendingReasoning = ""
		return out
	}

	addSampleFile := func(target *WorkBeatSummary, path string) {
		name := shortBeatFile(path)
		if name == "" || seenFiles[name] || len(target.SampleFiles) >= 3 {
			return
		}
		seenFiles[name] = true
		target.SampleFiles = append(target.SampleFiles, name)
	}

	tallyCall := func(target *WorkBeatSummary, c ToolCall) {
		target.TotalMs += c.DurationMs
		switch reg.Lookup(c.Name).Category() {
		case toolrender.CatRead:
			target.Reads++
			if p, _ := c.Args["path"].(string); p != "" {
				addSampleFile(target, p)
			}
		case toolrender.CatSearch:
			target.Searches++
		case toolrender.CatList:
			target.Lists++
		case toolrender.CatEdit:
			target.Edits++
			if p, _ := c.Args["path"].(string); p != "" {
				addSampleFile(target, p)
			}
		case toolrender.CatSubagent:
			target.Subagents++
		case toolrender.CatCommand:
			target.Commands++
		default:
			if c.Name != "todo" && c.Name != "ask_user" {
				target.Other++
			}
		}
		if c.State == "failed" {
			if recoveredCall[c.ID] {
				target.RecoveredErrors++
			} else {
				target.HasUnresolvedError = true
			}
		}
	}

	for _, step := range steps {
		reason := strings.TrimSpace(step.Reasoning)
		prose := strings.TrimSpace(step.Text)

		// Enrich Outcome Echo on every completed/failed call.
		enriched := make([]ToolCall, len(step.Calls))
		for i, c := range step.Calls {
			if c.Outcome == "" && (c.State == "completed" || c.State == "failed") {
				c.Outcome = reg.OutcomeEcho(c.ToCallInfo())
			}
			enriched[i] = c
			// Always accumulate turn-wide live counters for Workbench shared grammar.
			if c.State == "completed" || c.State == "failed" {
				tallyLiveOnly(&res.LiveBeat, c, reg, recoveredCall[c.ID])
			}
		}

		// True causal order: when an assistant message contains BOTH prose and tool calls,
		// the model spoke BEFORE invoking those calls. Emit prose first (attaching any
		// pre-prose reasoning for X-Ray) so it never splits this step's calls from the next step.
		if prose != "" {
			flushBeat()
			id := fmt.Sprintf("seq:%d:text", step.Seq)
			res.Blocks = append(res.Blocks, Block{
				ID:        id,
				Kind:      BlockAssistant,
				Text:      prose,
				Reasoning: takeReasoning(reason),
			})
			recordSeq(step.Seq, id)
			reason = ""
		}

		// Process calls in exact chronological order using deterministic structural rules
		// (zero bash allowlist guessing):
		//  - Hard Tier-3 anchors (CatEdit, unresolved failures, non-workbench running calls)
		//    flush any preceding beat and render explicitly (with paired inline diffs).
		//  - Intermediate calls (typed read/search/list, completed/recovered commands) fold
		//    into the open WorkBeat; single standalone commands promote cleanly on flush.
		emittedDiff := make([]bool, len(step.InlineDiffs))
		var pendingBeatCalls []ToolCall
		var pendingBeatDur int64
		flushStepBeatCalls := func() {
			if len(pendingBeatCalls) == 0 {
				return
			}
			beat := ensureBeat(step)
			for _, bc := range pendingBeatCalls {
				tallyCall(beat, bc)
			}
			beat.Steps = append(beat.Steps, BeatStep{
				Reasoning:  takeReasoning(reason),
				Calls:      pendingBeatCalls,
				DurationMs: pendingBeatDur,
			})
			reason = ""
			pendingBeatCalls = nil
			pendingBeatDur = 0
		}

		for idx, c := range enriched {
			// Skip pure UI-meta calls that already render via dedicated strips/docks.
			if c.Name == "todo" || c.Name == "ask_user" {
				continue
			}
			// In-flight running/pending tools are displayed by the Living Workbench while
			// the turn is actively running, avoiding duplicate stacked blocks & height jumps.
			if turnRunning && (c.State == "running" || c.State == "pending") {
				continue
			}

			cat := reg.Lookup(c.Name).Category()
			isUnresolvedFail := c.State == "failed" && !recoveredCall[c.ID]
			isActiveInTranscript := c.State == "running" || c.State == "pending"
			isHardAnchor := cat == toolrender.CatEdit || isUnresolvedFail || isActiveInTranscript

			if !isHardAnchor {
				pendingBeatCalls = append(pendingBeatCalls, c)
				pendingBeatDur += c.DurationMs
				continue
			}

			// Flush any preceding beat calls before emitting this hard Tier-3 anchor.
			flushStepBeatCalls()
			flushBeat()

			id := fmt.Sprintf("seq:%d:tools", step.Seq)
			if len(enriched) > 1 {
				if c.ID != "" {
					id = fmt.Sprintf("seq:%d:tool:%s", step.Seq, c.ID)
				} else {
					id = fmt.Sprintf("seq:%d:tool:%d", step.Seq, idx)
				}
			}
			blk := Block{
				ID:        id,
				Kind:      BlockToolGroup,
				Calls:     []ToolCall{c},
				Reasoning: takeReasoning(reason),
			}
			reason = ""
			res.Blocks = append(res.Blocks, blk)
			recordSeq(step.Seq, id)

			// Pair each edit call immediately with its matching inline diff.
			if c.ID != "" {
				for di := range step.InlineDiffs {
					if !emittedDiff[di] && di < len(step.DiffIDs) && step.DiffIDs[di] == c.ID {
						emittedDiff[di] = true
						d := step.InlineDiffs[di]
						did := fmt.Sprintf("seq:%d:diff:%s", step.Seq, step.DiffIDs[di])
						res.Blocks = append(res.Blocks, Block{
							ID:   did,
							Kind: BlockDiff,
							Diff: &d,
						})
						recordSeq(step.Seq, did)
					}
				}
			}
		}
		flushStepBeatCalls()

		if len(step.Subagents) > 0 {
			flushBeat()
			id := fmt.Sprintf("seq:%d:subagents", step.Seq)
			res.Blocks = append(res.Blocks, Block{
				ID:        id,
				Kind:      BlockSubagentTree,
				Subagents: step.Subagents,
				Reasoning: takeReasoning(reason),
			})
			reason = ""
			recordSeq(step.Seq, id)
		}
		for i := range step.InlineDiffs {
			if emittedDiff[i] {
				continue
			}
			flushBeat()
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

		// Carry forward any leftover reasoning (e.g. pure todo update or active running
		// call hidden into the Living Workbench) without creating an empty WorkBeat.
		if reason != "" {
			if openBeat != nil && beatHasCalls(openBeat) {
				openBeat.Steps = append(openBeat.Steps, BeatStep{Reasoning: takeReasoning(reason)})
			} else {
				appendPendingReasoning(reason)
			}
		}
	}

	// Flush any trailing WorkBeat with real calls.
	flushBeat()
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
	if c.State == "failed" && recovered {
		target.RecoveredErrors++
	}
}
