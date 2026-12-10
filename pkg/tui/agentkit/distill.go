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
// Chronicle Tape's Four-Tier Evidence Pyramid:
//   - Tier 4: Assistant prose (BlockAssistant, with optional attached Reasoning for X-Ray)
//   - Tier 3: World changes & verification (edit_file/Diff, ShellVerify, ShellMutate, Subagents, unresolved errors)
//   - Tier 2: Cross-step distilled WorkBeat (consecutive read/search/list/ShellRecon & recovered failures)
//   - Tier 1: Raw CoT reasoning nested inside beats or attached to prose (revealed in X-Ray mode)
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

	beatHasCalls := func(b *WorkBeatSummary) bool {
		if b == nil {
			return false
		}
		return b.Reads+b.Searches+b.Lists+b.Commands+b.Edits+b.Subagents+b.Other+b.RecoveredErrors > 0
	}

	flushBeat := func() {
		if openBeat == nil {
			return
		}
		if beatHasCalls(openBeat) {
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

		// Partition calls in this step into:
		//  - beatCalls: Tier-2 recon + recovered failed detours (fold into WorkBeat)
		//  - evidenceCalls: Tier-3 edits, ShellVerify, non-recovered ShellMutate, active running tools (when not hidden by workbench)
		var beatCalls []ToolCall
		var evidenceCalls []ToolCall
		for _, c := range enriched {
			// Skip pure UI-meta calls that already render via dedicated strips/docks.
			if c.Name == "todo" || c.Name == "ask_user" {
				continue
			}
			// In-flight running/pending tools are displayed by the Living Workbench while
			// the turn is actively running, avoiding duplicate stacked blocks & height jumps.
			if turnRunning && (c.State == "running" || c.State == "pending") {
				continue
			}
			info := c.ToCallInfo()
			isRecon := reg.IsReconCall(info)
			isRecoveredDetour := c.State == "failed" && recoveredCall[c.ID]

			if (isRecon && c.State != "failed") || isRecoveredDetour {
				beatCalls = append(beatCalls, c)
			} else {
				evidenceCalls = append(evidenceCalls, c)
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

		// Tier-2 recon & recovered detours coalesce across consecutive steps into a
		// single WorkBeat. Never spawn an empty 0-call WorkBeat purely from reasoning.
		if len(beatCalls) > 0 {
			beat := ensureBeat(step)
			var stepDur int64
			for _, c := range beatCalls {
				tallyCall(beat, c)
				stepDur += c.DurationMs
			}
			beat.Steps = append(beat.Steps, BeatStep{
				Reasoning:  takeReasoning(reason),
				Calls:      beatCalls,
				DurationMs: stepDur,
			})
			reason = ""
		}

		// Tier-3 evidence flushes any preceding open WorkBeat first so chronological
		// causality reads cleanly: [Explored ...] -> [Edited + Diff] -> [Verified + Echo] -> [Prose].
		if len(evidenceCalls) > 0 || len(step.Subagents) > 0 || len(step.InlineDiffs) > 0 {
			if len(evidenceCalls) == 0 && openBeat != nil && beatHasCalls(openBeat) && (reason != "" || pendingReasoning != "") {
				openBeat.Steps = append(openBeat.Steps, BeatStep{Reasoning: takeReasoning(reason)})
				reason = ""
			}
			flushBeat()
			emittedDiff := make([]bool, len(step.InlineDiffs))
			for idx, c := range evidenceCalls {
				id := fmt.Sprintf("seq:%d:tools", step.Seq)
				if len(evidenceCalls) > 1 {
					if c.ID != "" {
						id = fmt.Sprintf("seq:%d:tool:%s", step.Seq, c.ID)
					} else {
						id = fmt.Sprintf("seq:%d:tool:%d", step.Seq, idx)
					}
				}
				blk := Block{
					ID:    id,
					Kind:  BlockToolGroup,
					Calls: []ToolCall{c},
				}
				if idx == 0 {
					blk.Reasoning = takeReasoning(reason)
					reason = ""
				}
				res.Blocks = append(res.Blocks, blk)
				recordSeq(step.Seq, id)
				// Pair each edit call immediately with its matching inline diff so a
				// follow-up verify command (e.g. `go test`) never separates edit & diff.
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
			if len(step.Subagents) > 0 {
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

	// Flush any trailing WorkBeat with real recon calls.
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
