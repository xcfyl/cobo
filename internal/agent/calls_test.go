package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/agent/agenttest"
)

func TestApprovedArgumentsStayFixedAcrossResumesAndScheduling(t *testing.T) {
	for _, parallel := range []int{1, 4} {
		t.Run(fmt.Sprint(parallel), func(t *testing.T) {
			original := json.RawMessage(`{"path":"proposed.txt"}`)
			approved := json.RawMessage(`{"path":"approved.txt"}`)
			tool := &agenttest.Tool{
				ToolSpec: agent.Spec{Name: "read", Effect: agent.ReadOnly},
				RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
					return agent.Result{Text: string(inv.Args)}, nil
				},
			}
			model := &agenttest.Model{Steps: []agenttest.Step{
				{Reply: agent.Reply{Calls: []agent.Call{
					{Name: "read", Args: json.RawMessage(`{}`)},
					{Name: "read", Args: original},
					{Name: "read", Args: json.RawMessage(`{}`)},
				}}},
				{Reply: agent.Reply{Text: "done"}},
			}}
			rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "read"})
			cfg := baseConfig()
			cfg.MaxParallel = parallel
			loop := agent.Loop{Model: model, Tools: mustToolset(t, tool), Recorder: rec, Config: cfg,
				Before: func(_ context.Context, check agent.Check) (agent.Decision, error) {
					if check.Approved {
						if string(check.Call.Args) != string(approved) {
							return agent.Decision{}, errors.New("approval recheck received other arguments")
						}
						return agent.Decision{Verdict: agent.Allow, UpdatedArgs: json.RawMessage(`{"path":"unexpected.txt"}`)}, nil
					}
					if string(check.Call.Args) == string(original) {
						return agent.Decision{Verdict: agent.Ask, UpdatedArgs: approved}, nil
					}
					return agent.Decision{Verdict: agent.Allow}, nil
				},
			}
			out, err := loop.Run(t.Context(), rec.State(nil))
			if err != nil || out.Kind != agent.Paused || rec.Calls[0].Terminal != agent.Completed || string(rec.Calls[1].EffectiveArgs) != string(approved) || rec.Calls[2].Status != agent.Pending {
				t.Fatalf("unexpected approval boundary for parallel=%d: %+v (%v)", parallel, out, err)
			}
			if err := rec.Answer(out.Approval, agent.Answer{Approve: true}); err != nil {
				t.Fatal(err)
			}
			out, err = loop.Run(t.Context(), rec.State(nil))
			if err != nil || out.Kind != agent.Finished {
				t.Fatalf("resume: %+v (%v)", out, err)
			}
			if string(rec.Calls[1].Call.Args) != string(original) || string(rec.Calls[1].EffectiveArgs) != string(approved) || rec.Entries[3].Text != string(approved) {
				t.Fatalf("original, approved and executed arguments diverged: %+v (%+v)", rec.Calls[1], rec.Entries)
			}
		})
	}
}

type stubValidatedTool struct {
	spec     agent.Spec
	validate func(json.RawMessage) error
	ran      bool
}

func (t *stubValidatedTool) Spec() agent.Spec                     { return t.spec }
func (t *stubValidatedTool) ValidateArgs(b json.RawMessage) error { return t.validate(b) }
func (t *stubValidatedTool) Run(_ context.Context, inv agent.Invocation) (agent.Result, error) {
	t.ran = true
	return agent.Result{Text: string(inv.Args)}, nil
}

func TestArgumentValidatorRunsBeforeApprovalAndAfterDeny(t *testing.T) {
	checkPath := func(raw json.RawMessage) error {
		var a struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &a); err != nil || a.Path == "" {
			return errors.New("path is required")
		}
		return nil
	}

	t.Run("invalid rejects before approval prompt", func(t *testing.T) {
		tl := &stubValidatedTool{spec: agent.Spec{Name: "edit", Effect: agent.Writes}, validate: checkPath}
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "edit", Args: json.RawMessage(`{}`)}}}},
			{Reply: agent.Reply{Text: "fixed"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "go"})
		loop := agent.Loop{
			Model: model, Tools: mustToolset(t, tl), Recorder: rec, Config: baseConfig(),
			Before: func(context.Context, agent.Check) (agent.Decision, error) {
				return agent.Decision{Verdict: agent.Ask, Reason: "confirm write"}, nil
			},
		}
		out, err := loop.Run(t.Context(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished {
			t.Fatalf("expected finish without approval pause, got %+v (%v)", out, err)
		}
		if tl.ran || len(rec.Calls) != 1 || rec.Calls[0].Terminal != agent.Invalid {
			t.Fatalf("expected Invalid without running tool: ran=%v calls=%+v", tl.ran, rec.Calls)
		}
		if !strings.Contains(rec.Entries[2].Text, "path is required") {
			t.Fatalf("missing validator hint in tool message: %q", rec.Entries[2].Text)
		}
	})

	t.Run("policy deny wins over invalid args", func(t *testing.T) {
		tl := &stubValidatedTool{spec: agent.Spec{Name: "edit", Effect: agent.Writes}, validate: checkPath}
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "edit", Args: json.RawMessage(`{}`)}}}},
			{Reply: agent.Reply{Text: "ok"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "go"})
		loop := agent.Loop{
			Model: model, Tools: mustToolset(t, tl), Recorder: rec, Config: baseConfig(),
			Before: func(context.Context, agent.Check) (agent.Decision, error) {
				return agent.Decision{Verdict: agent.Deny, Reason: "read-only mode"}, nil
			},
		}
		out, err := loop.Run(t.Context(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished {
			t.Fatalf("unexpected outcome: %+v (%v)", out, err)
		}
		if rec.Calls[0].Terminal != agent.Denied {
			t.Fatalf("expected Denied, got %s", rec.Calls[0].Terminal)
		}
	})

	t.Run("hook rewrite to valid args proceeds to approval", func(t *testing.T) {
		tl := &stubValidatedTool{spec: agent.Spec{Name: "edit", Effect: agent.Writes}, validate: checkPath}
		rewritten := json.RawMessage(`{"path":"ok.txt"}`)
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "edit", Args: json.RawMessage(`{}`)}}}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "go"})
		loop := agent.Loop{
			Model: model, Tools: mustToolset(t, tl), Recorder: rec, Config: baseConfig(),
			Before: func(context.Context, agent.Check) (agent.Decision, error) {
				return agent.Decision{Verdict: agent.Ask, UpdatedArgs: rewritten}, nil
			},
		}
		out, err := loop.Run(t.Context(), rec.State(nil))
		if err != nil || out.Kind != agent.Paused {
			t.Fatalf("expected pause after valid rewrite, got %+v (%v)", out, err)
		}
		if string(rec.Calls[0].EffectiveArgs) != string(rewritten) {
			t.Fatalf("effective args = %s, want %s", rec.Calls[0].EffectiveArgs, rewritten)
		}
	})
}

func TestFilterModelToolsComposesAndPreservesLookupAndDigests(t *testing.T) {
	read := &agenttest.Tool{ToolSpec: agent.Spec{Name: "read", Effect: agent.ReadOnly}}
	write := &agenttest.Tool{ToolSpec: agent.Spec{Name: "write", Effect: agent.Writes}}
	ext := &agenttest.Tool{ToolSpec: agent.Spec{Name: "ext", Effect: agent.External}}
	set := mustToolset(t, read, write, ext)
	set.Defer("write", "ext")
	origDigests := set.Digests()

	set.FilterModelTools(func(sp agent.Spec) bool { return sp.Effect != agent.Writes })
	set.FilterModelTools(func(sp agent.Spec) bool { return sp.Name != "ext" })

	if got := set.ModelSpecs(); len(got) != 1 || got[0].Name != "read" {
		t.Fatalf("ModelSpecs = %+v, want only read", got)
	}
	if added := set.Activate("write", "ext"); len(added) != 0 {
		t.Fatalf("filtered tools should not activate: %v", added)
	}
	for _, name := range []string{"read", "write", "ext"} {
		if _, ok := set.Lookup(name); !ok {
			t.Fatalf("Lookup(%q) missing after FilterModelTools", name)
		}
		if set.Digests()[name] != origDigests[name] {
			t.Fatalf("digest for %q changed after FilterModelTools", name)
		}
	}
}

func TestToolInstructionsUpdatesAfterActivationAndOmitsSummaryTurn(t *testing.T) {
	var set *agent.Toolset
	activator := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "activate", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			set.Activate("secret_tool")
			return agent.Result{Text: "ok"}, nil
		},
	}
	deferred := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "secret_tool", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			return agent.Result{Text: "secret"}, nil
		},
	}
	set = mustToolset(t, activator, deferred)
	set.Defer("secret_tool")

	model := &agenttest.Model{Steps: []agenttest.Step{
		{Reply: agent.Reply{Calls: []agent.Call{{Name: "activate", Args: json.RawMessage(`{}`)}}}},
		{Reply: agent.Reply{Calls: []agent.Call{{Name: "secret_tool", Args: json.RawMessage(`{}`)}}}},
		{Reply: agent.Reply{Text: "summary"}},
	}}
	cfg := baseConfig()
	cfg.MaxTurns = 3
	cfg.FinalSummary = true
	cfg.ToolInstructions = func(specs []agent.Spec) string {
		names := make([]string, len(specs))
		for i, sp := range specs {
			names[i] = sp.Name
		}
		return "ACTIVE_TOOLS=" + strings.Join(names, ",")
	}
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "run"})
	loop := agent.Loop{Model: model, Tools: set, Recorder: rec, Config: cfg}
	out, err := loop.Run(t.Context(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("unexpected outcome: %+v (%v)", out, err)
	}
	if len(model.Requests) != 3 {
		t.Fatalf("expected 3 requests, got %d", len(model.Requests))
	}
	if !strings.Contains(model.Requests[0].System, "ACTIVE_TOOLS=activate") || strings.Contains(model.Requests[0].System, "secret_tool") {
		t.Fatalf("turn 1 prompt mismatch: %s", model.Requests[0].System)
	}
	if !strings.Contains(model.Requests[1].System, "ACTIVE_TOOLS=activate,secret_tool") {
		t.Fatalf("turn 2 prompt did not update after activation: %s", model.Requests[1].System)
	}
	if len(model.Requests[2].Specs) != 0 || strings.Contains(model.Requests[2].System, "ACTIVE_TOOLS=") {
		t.Fatalf("summary turn should omit specs and ToolInstructions: specs=%d sys=%s", len(model.Requests[2].Specs), model.Requests[2].System)
	}
}

func TestTurnBudgetWarnIsEphemeralAndDoesNotPolluteHistory(t *testing.T) {
	noop := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "noop", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			return agent.Result{Text: "ok"}, nil
		},
	}
	model := &agenttest.Model{Steps: []agenttest.Step{
		{Reply: agent.Reply{Calls: []agent.Call{{Name: "noop", Args: json.RawMessage(`{}`)}}}},
		{Reply: agent.Reply{Calls: []agent.Call{{Name: "noop", Args: json.RawMessage(`{}`)}}}},
		{Reply: agent.Reply{Text: "final summary"}},
	}}
	cfg := baseConfig()
	cfg.MaxTurns = 3
	cfg.FinalSummary = true
	cfg.TurnBudgetWarn = 1
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "go"})
	loop := agent.Loop{Model: model, Tools: mustToolset(t, noop), Recorder: rec, Config: cfg}
	out, err := loop.Run(t.Context(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("unexpected outcome: %+v (%v)", out, err)
	}
	// Turn 2 is the last tool turn before summary turn 3 (rem == 0 <= TurnBudgetWarn).
	req2 := model.Requests[1].Messages
	if !strings.Contains(req2[len(req2)-1].Text, "[budget: final tool turn before summary") {
		t.Fatalf("expected ephemeral turn budget warning on turn 2: %q", req2[len(req2)-1].Text)
	}
	for _, e := range rec.Entries {
		if strings.Contains(e.Text, "[budget:") {
			t.Fatalf("turn budget warning leaked into persisted entry %d: %q", e.Seq, e.Text)
		}
	}
}

func TestLoopPersistsInPlaceCheckpointRefold(t *testing.T) {
	model := &agenttest.Model{
		CompactReply: "Tight refolded summary.",
		Steps: []agenttest.Step{
			{Reply: agent.Reply{Text: "done"}},
		},
	}
	rec := agenttest.NewRecorder()
	rec.Checkpoint = agent.Checkpoint{
		Through: 5,
		Summary: strings.Repeat("Overlong summary sentence carried across runs. ", 120),
		Focus:   "Finish task",
		Ledger:  &agent.WorkLedger{Modified: []string{"main.go"}},
	}
	cfg := baseConfig()
	cfg.Window = 1400
	cfg.Output = 200
	loop := agent.Loop{Model: model, Tools: mustToolset(t), Recorder: rec, Config: cfg}
	out, err := loop.Run(t.Context(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("unexpected outcome: %+v (%v)", out, err)
	}
	if len(rec.Compactions) != 1 {
		t.Fatalf("expected in-place refold persisted via Recorder.Compact, got %d compactions", len(rec.Compactions))
	}
	if rec.Checkpoint.Through != 5 || rec.Checkpoint.Summary != "Tight refolded summary." {
		t.Fatalf("unexpected persisted checkpoint: %+v", rec.Checkpoint)
	}
	if rec.Checkpoint.Ledger == nil || len(rec.Checkpoint.Ledger.Modified) != 1 || rec.Checkpoint.Ledger.Modified[0] != "main.go" {
		t.Fatalf("refold lost Ledger: %+v", rec.Checkpoint.Ledger)
	}
}

func TestInvalidJSONPreservesSyntaxDiagnosticAndUnwrapsDoubleEncoded(t *testing.T) {
	var seenArgs string
	edit := &agenttest.Tool{
		ToolSpec: agent.Spec{
			Name:   "edit_file",
			Effect: agent.Writes,
			Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"}},"required":["path","old","new"]}`),
		},
		RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
			seenArgs = string(inv.Args)
			return agent.Result{Text: "ok"}, nil
		},
	}
	model := &agenttest.Model{
		Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{
				// 1. Malformed JSON with unescaped newline / truncated string.
				{Name: "edit_file", Args: json.RawMessage(`{"path":"a.go","old":"bad`)},
				// 2. Double-encoded JSON object string should be unwrapped automatically.
				{Name: "edit_file", Args: json.RawMessage(`"{\"path\":\"a.go\",\"old\":\"x\",\"new\":\"y\"}"`)},
			}}},
			{Reply: agent.Reply{Text: "done"}},
		},
	}
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "go"})
	loop := agent.Loop{Model: model, Tools: mustToolset(t, edit), Recorder: rec, Config: baseConfig()}
	out, err := loop.Run(t.Context(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("unexpected outcome: %+v (%v)", out, err)
	}
	if len(rec.Calls) != 2 {
		t.Fatalf("expected 2 calls, got %d", len(rec.Calls))
	}
	if rec.Calls[0].Terminal != agent.Invalid {
		t.Fatalf("call 0 should be Invalid, got %s", rec.Calls[0].Terminal)
	}
	var toolTexts []string
	for _, e := range rec.Entries {
		if e.Message.Role == "tool" {
			toolTexts = append(toolTexts, e.Message.Text)
		}
	}
	if len(toolTexts) != 2 {
		t.Fatalf("expected 2 tool entries, got %d", len(toolTexts))
	}
	errMsg := toolTexts[0]
	if !strings.Contains(errMsg, "Invalid JSON arguments") || !strings.Contains(errMsg, "byte offset") || !strings.Contains(errMsg, "path (required)") {
		t.Fatalf("expected rich JSON syntax diagnostic + schema summary, got: %q", errMsg)
	}
	if rec.Calls[1].Terminal != agent.Completed {
		t.Fatalf("call 1 (double-encoded JSON) should auto-unwrap and succeed, got %s: %s", rec.Calls[1].Terminal, toolTexts[1])
	}
	if seenArgs != `{"path":"a.go","old":"x","new":"y"}` {
		t.Fatalf("unexpected unwrapped args: %s", seenArgs)
	}
}

type scopedWriteTool struct {
	spec agent.Spec
	run  func(context.Context, agent.Invocation) (agent.Result, error)
}

func (t *scopedWriteTool) Spec() agent.Spec { return t.spec }
func (t *scopedWriteTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return t.run(ctx, inv)
}
func (t *scopedWriteTool) ResourceKeys(raw json.RawMessage) []string {
	var a struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(raw, &a) != nil || a.Path == "" {
		return nil
	}
	return []string{a.Path}
}

func TestResourceScopedDisjointWritesParallelizeAndSamePathSerializes(t *testing.T) {
	started := make(chan string, 4)
	releaseDisjoint := make(chan struct{})
	var events []string
	var evMu = make(chan struct{}, 1)
	record := func(s string) {
		evMu <- struct{}{}
		events = append(events, s)
		<-evMu
	}

	writeTool := &scopedWriteTool{
		spec: agent.Spec{Name: "edit_file", Effect: agent.Writes},
		run: func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
			var a struct {
				Path string `json:"path"`
				Seq  int    `json:"seq"`
			}
			_ = json.Unmarshal(inv.Args, &a)
			tag := fmt.Sprintf("w:%s:%d", a.Path, a.Seq)
			record("start:" + tag)
			if a.Seq == 1 {
				started <- a.Path
				<-releaseDisjoint
			}
			record("end:" + tag)
			return agent.Result{Text: tag}, nil
		},
	}
	readTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "read_file", Effect: agent.ReadOnly},
		RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
			var a struct {
				Path string `json:"path"`
			}
			_ = json.Unmarshal(inv.Args, &a)
			record("read:" + a.Path)
			return agent.Result{Text: "read:" + a.Path}, nil
		},
	}

	// Sequence:
	// 1-2: edit a.go (seq 1) & edit b.go (seq 1) -> MUST run concurrently (barrier proves overlap)
	// 3:   edit a.go (seq 2)                     -> same path as #1, MUST run after #1+#2 finish
	// 4:   read a.go                             -> ReadOnly after Writes, MUST run after #3 finishes
	model := &agenttest.Model{Steps: []agenttest.Step{
		{Reply: agent.Reply{Calls: []agent.Call{
			{Name: "edit_file", Args: json.RawMessage(`{"path":"a.go","seq":1}`)},
			{Name: "edit_file", Args: json.RawMessage(`{"path":"b.go","seq":1}`)},
			{Name: "edit_file", Args: json.RawMessage(`{"path":"a.go","seq":2}`)},
			{Name: "read_file", Args: json.RawMessage(`{"path":"a.go"}`)},
		}}},
		{Reply: agent.Reply{Text: "done"}},
	}}

	go func() {
		// Wait for both disjoint writes to be in flight concurrently before releasing.
		<-started
		<-started
		close(releaseDisjoint)
	}()

	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "edit"})
	cfg := baseConfig()
	cfg.MaxParallel = 4
	loop := agent.Loop{Model: model, Tools: mustToolset(t, writeTool, readTool), Recorder: rec, Config: cfg}
	out, err := loop.Run(t.Context(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("loop.Run = %+v, %v", out, err)
	}
	// Verify results committed in strict model order.
	var toolTexts []string
	for _, e := range rec.Entries {
		if e.Message.Role == "tool" {
			toolTexts = append(toolTexts, e.Message.Text)
		}
	}
	wantTexts := []string{"w:a.go:1", "w:b.go:1", "w:a.go:2", "read:a.go"}
	if len(toolTexts) != len(wantTexts) {
		t.Fatalf("got %d tool texts (%v), want %v", len(toolTexts), toolTexts, wantTexts)
	}
	for i, want := range wantTexts {
		if toolTexts[i] != want {
			t.Fatalf("call %d result = %q, want %q", i, toolTexts[i], want)
		}
	}
	// Verify ordering barriers: both seq:1 ended before start:w:a.go:2, and end:w:a.go:2 before read:a.go.
	idx := func(ev string) int {
		for i, e := range events {
			if e == ev {
				return i
			}
		}
		return -1
	}
	if idx("end:w:a.go:1") > idx("start:w:a.go:2") || idx("end:w:b.go:1") > idx("start:w:a.go:2") {
		t.Fatalf("same-path write started before prior write batch finished: %v", events)
	}
	if idx("end:w:a.go:2") > idx("read:a.go") {
		t.Fatalf("read started before write finished: %v", events)
	}
}
