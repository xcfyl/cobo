package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

type callAction uint8

const (
	executeCall callAction = iota
	finishCall
	requestApproval
	waitForApproval
	recoverCall
)

type preparedCall struct {
	action   callAction
	call     Call
	tool     Tool
	answer   *Answer
	result   Result
	approval ApprovalRequest
}

func isParallelSafe(tool Tool, args json.RawMessage) bool {
	if parallel, ok := tool.(Parallelizable); ok {
		return parallel.CanParallel(args)
	}
	return tool.Spec().Effect == ReadOnly
}

type batchKind uint8

const (
	batchNone batchKind = iota
	batchParallel
	batchWrite
)

func writeResourceKeys(tool Tool, args json.RawMessage) []string {
	if tool == nil || tool.Spec().Effect != Writes {
		return nil
	}
	scoped, ok := tool.(ResourceScoped)
	if !ok {
		return nil
	}
	raw := scoped.ResourceKeys(args)
	if len(raw) == 0 {
		return nil
	}
	keys := make([]string, 0, len(raw))
	for _, k := range raw {
		k = strings.TrimSpace(k)
		if k == "" {
			return nil
		}
		keys = append(keys, k)
	}
	return keys
}

func keysDisjoint(used map[string]struct{}, keys []string) bool {
	if len(keys) == 0 {
		return false
	}
	for _, k := range keys {
		if _, exists := used[k]; exists {
			return false
		}
	}
	return true
}

func validCallArgs(args json.RawMessage) bool {
	args = bytes.TrimSpace(args)
	return len(args) > 0 && args[0] == '{' && json.Valid(args)
}

func sanitizeCallArgs(c *Call) {
	raw := bytes.TrimSpace(c.Args)
	if len(raw) == 0 {
		c.ParseErr = "empty arguments"
		c.Args = json.RawMessage("null")
		return
	}
	// Unwrap double-encoded JSON object strings (e.g. "{\"path\":\"a.go\"}")
	// emitted by some OpenAI-compatible gateways/models.
	if raw[0] == '"' && json.Valid(raw) {
		var inner string
		if json.Unmarshal(raw, &inner) == nil {
			if u := bytes.TrimSpace([]byte(inner)); len(u) > 0 && u[0] == '{' && json.Valid(u) {
				c.Args = u
				return
			}
		}
	}
	if !json.Valid(raw) {
		var probe any
		err := json.Unmarshal(raw, &probe)
		c.ParseErr = formatJSONSyntaxDiagnostic(raw, err)
		if len(raw) > 512 {
			c.RawArgs = strings.ToValidUTF8(string(raw[:512]), "") + "…"
		} else {
			c.RawArgs = strings.ToValidUTF8(string(raw), "")
		}
		c.Args = json.RawMessage("null")
		return
	}
	c.Args = raw
	if raw[0] != '{' {
		c.ParseErr = fmt.Sprintf("expected a JSON object, got %s", describeJSONKind(raw))
	}
}

func describeJSONKind(raw []byte) string {
	if len(raw) == 0 {
		return "empty value"
	}
	switch raw[0] {
	case '[':
		return "JSON array"
	case '"':
		return "JSON string"
	case 't', 'f':
		return "JSON boolean"
	case 'n':
		return "JSON null"
	default:
		return "JSON number"
	}
}

func formatJSONSyntaxDiagnostic(raw []byte, err error) string {
	if err == nil {
		return "malformed JSON"
	}
	var syn *json.SyntaxError
	if errors.As(err, &syn) && syn.Offset > 0 {
		off := int(syn.Offset) - 1
		if off < 0 {
			off = 0
		}
		if off > len(raw) {
			off = len(raw)
		}
		start := max(0, off-24)
		end := min(len(raw), off+24)
		snippet := strings.ToValidUTF8(string(raw[start:end]), "")
		return fmt.Sprintf("%s at byte offset %d (near %q)", syn.Error(), syn.Offset, snippet)
	}
	return err.Error()
}

func schemaParameterSummary(rawSchema json.RawMessage) string {
	if len(rawSchema) == 0 {
		return ""
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if json.Unmarshal(rawSchema, &schema) != nil || len(schema.Properties) == 0 {
		return ""
	}
	reqSet := make(map[string]bool, len(schema.Required))
	for _, r := range schema.Required {
		reqSet[r] = true
	}
	names := make([]string, 0, len(schema.Properties))
	for k := range schema.Properties {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		if reqSet[k] {
			parts = append(parts, k+" (required)")
		} else {
			parts = append(parts, k)
		}
	}
	return strings.Join(parts, ", ")
}

func formatInvalidCallArgsError(call Call, spec Spec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Invalid JSON arguments for tool %q", call.Name)
	if call.ParseErr != "" {
		fmt.Fprintf(&b, ": %s.", call.ParseErr)
	} else {
		b.WriteString(": expected a complete JSON object.")
	}
	if summary := schemaParameterSummary(spec.Schema); summary != "" {
		fmt.Fprintf(&b, " Valid parameters: %s.", summary)
	}
	b.WriteString(" Fix the JSON syntax (or split large edits into smaller calls) and retry.")
	return b.String()
}

// calls prepares each call through the same policy path. Only the scheduling
// of prepared calls varies, and results always commit in model order.
func (r *runner) calls(ctx context.Context, open []CallState) (string, error) {
	if len(open) == 0 {
		return "", nil
	}
	batch := make([]preparedCall, 0, min(r.cfg.MaxParallel, len(open)))
	kind := batchNone
	writeKeys := make(map[string]struct{})
	flush := func() error {
		err := r.runBatch(ctx, batch)
		batch = batch[:0]
		kind = batchNone
		clear(writeKeys)
		return err
	}
	for i, state := range open {
		tool, _ := r.Tools.Lookup(state.Call.Name)
		if len(batch) > 0 {
			steering, err := r.hasSteering(ctx, state)
			if err != nil {
				return "", err
			}
			if steering || !mayJoinBatch(state, tool, kind, writeKeys) {
				if err := flush(); err != nil {
					return "", err
				}
			}
		}
		if len(batch) == 0 {
			if skipped, err := r.skipForSteering(ctx, open[i:]); skipped || err != nil {
				return "", err
			}
		}
		plan, err := r.prepareCall(ctx, state, tool)
		readParallel := r.cfg.MaxParallel > 1 && err == nil && plan.action == executeCall && isParallelSafe(plan.tool, plan.call.Args)
		var planKeys []string
		if !readParallel && r.cfg.MaxParallel > 1 && err == nil && plan.action == executeCall {
			planKeys = writeResourceKeys(plan.tool, plan.call.Args)
		}
		writeParallel := len(planKeys) > 0
		if len(batch) > 0 {
			canJoin := (kind == batchParallel && readParallel) ||
				(kind == batchWrite && writeParallel && keysDisjoint(writeKeys, planKeys))
			if !canJoin {
				if flushErr := flush(); flushErr != nil {
					return "", flushErr
				}
				if skipped, steerErr := r.skipForSteering(ctx, open[i:]); skipped || steerErr != nil {
					return "", steerErr
				}
				if ctx.Err() != nil && plan.action == requestApproval {
					plan, err = cancelledCall(ctx, plan)
				}
			}
		}
		if err != nil {
			return "", err
		}
		switch plan.action {
		case executeCall:
			batch = append(batch, plan)
			if len(batch) == 1 {
				switch {
				case readParallel:
					kind = batchParallel
				case writeParallel:
					kind = batchWrite
					for _, k := range planKeys {
						writeKeys[k] = struct{}{}
					}
				default:
					kind = batchNone
				}
			} else if kind == batchWrite {
				for _, k := range planKeys {
					writeKeys[k] = struct{}{}
				}
			}
			if kind == batchNone || len(batch) == r.cfg.MaxParallel {
				if err := flush(); err != nil {
					return "", err
				}
			}
		case finishCall:
			if err := r.finish(ctx, plan.call, plan.result, false); err != nil {
				return "", err
			}
		case requestApproval:
			return r.Recorder.Await(plan.call, plan.approval)
		case waitForApproval:
			return state.Approval, nil
		case recoverCall:
			if err := r.recover(ctx, state, plan.call, tool); err != nil {
				return "", err
			}
		}
	}
	return "", flush()
}

// mayJoinBatch avoids running hooks for a serial call before the prior batch
// runs. Eligibility is checked again against the final arguments after hooks.
func mayJoinBatch(state CallState, tool Tool, kind batchKind, writeKeys map[string]struct{}) bool {
	if tool == nil || state.Status != Pending && state.Status != Answered {
		return false
	}
	args := state.Call.Args
	if len(state.EffectiveArgs) != 0 {
		args = state.EffectiveArgs
	}
	switch kind {
	case batchParallel:
		return isParallelSafe(tool, args)
	case batchWrite:
		if isParallelSafe(tool, args) {
			return false
		}
		return keysDisjoint(writeKeys, writeResourceKeys(tool, args))
	default:
		return false
	}
}

func (r *runner) hasSteering(ctx context.Context, state CallState) (bool, error) {
	if ctx.Err() != nil || state.Status != Pending && state.Status != Answered {
		return false, nil
	}
	checker, ok := r.Recorder.(SteeringChecker)
	if !ok {
		return false, nil
	}
	return checker.HasSteering()
}

func (r *runner) skipForSteering(ctx context.Context, remaining []CallState) (bool, error) {
	steering, err := r.hasSteering(ctx, remaining[0])
	if err != nil || !steering {
		return false, err
	}
	for _, state := range remaining {
		if err := r.finish(ctx, state.Call, Result{
			Status: NotStarted,
			Text:   "Tool skipped because the user sent a steering instruction.",
		}, false); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (r *runner) prepareCall(ctx context.Context, state CallState, tool Tool) (preparedCall, error) {
	call := state.Call
	if len(state.EffectiveArgs) != 0 {
		call.Args = state.EffectiveArgs
	}
	plan := preparedCall{call: call, tool: tool, answer: state.Answer}
	switch state.Status {
	case Awaiting:
		plan.action = waitForApproval
		return plan, nil
	case Running:
		plan.action = recoverCall
		return plan, nil
	case Pending, Answered:
	default:
		return plan, fmt.Errorf("invalid tool call status %d", state.Status)
	}
	if ctx.Err() != nil {
		return cancelledCall(ctx, plan)
	}
	if tool == nil {
		return plan.finish(Invalid, fmt.Sprintf("Unknown tool %q. Use one of the available tools.", call.Name)), nil
	}
	spec := tool.Spec()
	if state.SpecDigest != "" && spec.Digest() != state.SpecDigest {
		return plan.finish(Invalid, fmt.Sprintf("Tool %q definition changed since this call was planned.", call.Name)), nil
	}
	if !validCallArgs(call.Args) {
		return plan.finish(Invalid, formatInvalidCallArgsError(call, spec)), nil
	}
	approved := state.Status == Answered
	if approved && (state.Answer == nil || !state.Answer.Approve) {
		text := "The user declined this call."
		if state.Answer != nil && strings.TrimSpace(state.Answer.Note) != "" {
			text += " Note from the user: " + state.Answer.Note
		}
		return plan.finish(Denied, text), nil
	}
	if !approved {
		if norm, ok := tool.(ArgumentNormalizer); ok {
			if canonical, normErr := norm.NormalizeArgs(call.Args); normErr == nil && validCallArgs(canonical) {
				call.Args = canonical
				plan.call.Args = canonical
			}
		}
	}
	decision := Decision{Verdict: Allow}
	if r.Before != nil {
		var err error
		decision, err = r.Before(ctx, Check{Call: call, Spec: spec, Approved: approved})
		if ctx.Err() != nil {
			return cancelledCall(ctx, plan)
		}
		if err != nil {
			return plan, err
		}
	}
	if decision.Verdict == Deny {
		text := "Call denied by policy."
		if decision.Reason != "" {
			text += " " + decision.Reason
		}
		return plan.finish(Denied, text), nil
	}
	if !approved && len(decision.UpdatedArgs) != 0 {
		if !validCallArgs(decision.UpdatedArgs) {
			return plan.finish(Invalid, "A before-tool hook returned invalid arguments."), nil
		}
		plan.call.Args = bytes.TrimSpace(decision.UpdatedArgs)
	}
	if validator, ok := tool.(ArgumentValidator); ok {
		if err := validator.ValidateArgs(plan.call.Args); err != nil {
			return plan.finish(Invalid, err.Error()), nil
		}
	}
	switch decision.Verdict {
	case Allow:
	case Ask:
		if !approved {
			plan.action = requestApproval
			plan.approval = ApprovalRequest{Reason: decision.Reason, Kind: decision.Kind}
		}
	default:
		return plan, fmt.Errorf("invalid tool policy verdict %d", decision.Verdict)
	}
	return plan, nil
}

func (p preparedCall) finish(status Status, text string) preparedCall {
	p.action = finishCall
	p.result = Result{Status: status, Text: text}
	return p
}

func cancelledCall(ctx context.Context, plan preparedCall) (preparedCall, error) {
	if isShutdown(ctx) {
		return plan, ErrShutdown
	}
	return plan.finish(NotStarted, "Tool did not start because the run was cancelled."), nil
}

func (r *runner) runBatch(ctx context.Context, batch []preparedCall) error {
	if ctx.Err() != nil {
		for _, item := range batch {
			plan, err := cancelledCall(ctx, item)
			if err != nil {
				return err
			}
			if err := r.finish(ctx, plan.call, plan.result, false); err != nil {
				return err
			}
		}
		return nil
	}
	for _, item := range batch {
		if err := r.Recorder.Begin(item.call); err != nil {
			return err
		}
	}
	if len(batch) == 0 {
		return nil
	}
	if len(batch) == 1 {
		item := batch[0]
		result, err := r.execute(ctx, item.tool, item.call, item.answer)
		if err != nil {
			return err
		}
		return r.finish(ctx, item.call, result, true)
	}
	results := make([]Result, len(batch))
	errs := make([]error, len(batch))
	var wg sync.WaitGroup
	for i, item := range batch {
		wg.Go(func() {
			results[i], errs[i] = r.execute(ctx, item.tool, item.call, item.answer)
		})
	}
	wg.Wait()
	var batchErr error
	for _, err := range errs {
		if errors.Is(err, ErrShutdown) {
			return ErrShutdown
		}
		if batchErr == nil {
			batchErr = err
		}
	}
	if batchErr != nil {
		return batchErr
	}
	for i, item := range batch {
		if err := r.finish(ctx, item.call, results[i], true); err != nil {
			return err
		}
	}
	return nil
}

const unknownResult = "The previous run stopped before this call's result was recorded. Its effect is unknown. Inspect the current state before repeating it."

func (r *runner) recover(ctx context.Context, state CallState, call Call, tool Tool) error {
	if isShutdown(ctx) {
		return ErrShutdown
	}
	// Legacy running records lack the final arguments. Preserve their uncertainty
	// instead of replaying an invocation that a hook might have changed.
	sameSpec := tool != nil && (state.SpecDigest == "" || tool.Spec().Digest() == state.SpecDigest)
	if sameSpec && ctx.Err() == nil && validCallArgs(state.EffectiveArgs) {
		if reconciler, ok := tool.(Reconciler); ok {
			if result, found, err := reconciler.Reconcile(ctx, call); err == nil && found {
				return r.finish(ctx, call, result, false)
			}
		}
		if ctx.Err() == nil && tool.Spec().Effect == ReadOnly {
			result, err := r.execute(ctx, tool, call, state.Answer)
			if err != nil {
				return err
			}
			return r.finish(ctx, call, result, true)
		}
	}
	if isShutdown(ctx) {
		return ErrShutdown
	}
	return r.finish(ctx, call, Result{Status: Unknown, Text: unknownResult}, false)
}

func (r *runner) execute(ctx context.Context, tool Tool, c Call, ans *Answer) (Result, error) {
	if ctx.Err() != nil {
		plan, err := cancelledCall(ctx, preparedCall{call: c})
		return plan.result, err
	}
	var recErr error
	res, err := tool.Run(ctx, Invocation{
		CallID: c.ID,
		Args:   c.Args,
		Answer: ans,
		Output: func(chunks []OutputChunk, truncated bool) error {
			err := r.Recorder.Output(c, chunks, truncated)
			if err != nil && recErr == nil {
				recErr = err
			}
			return err
		},
	})
	if recErr != nil {
		return Result{}, recErr
	}
	if err != nil {
		if isShutdown(ctx) {
			return Result{}, ErrShutdown
		}
		if res.Status == "" || res.Status == Completed {
			res.Status = Failed
			if ctx.Err() != nil {
				res.Status = Cancelled
			}
		}
		if res.Text != "" {
			res.Text = err.Error() + "\n" + res.Text
		} else {
			res.Text = err.Error()
		}
	}
	if res.Status == "" {
		res.Status = Completed
	}
	return res, nil
}

func (r *runner) finish(ctx context.Context, c Call, res Result, runAfter bool) error {
	if runAfter && r.After != nil && ctx.Err() == nil {
		if updated, err := r.After(ctx, c, res); err == nil {
			res = updated
		}
	}
	res.Text = limitWithSpill(res.Text, r.cfg.ResultBytes, r.cfg.OutputSpillDir, c.ID)
	var doomErr error
	if runAfter && r.cfg.DoomLoopThreshold > 0 && ctx.Err() == nil {
		warn, halt := r.doom.observe(r.cfg.DoomLoopThreshold, c, res)
		if warn != "" {
			res.Text += warn
		}
		doomErr = halt
	}
	seq, err := r.Recorder.Finish(c, res)
	if err == nil {
		r.history = append(r.history, Entry{Seq: seq, Message: res.Message(c.ID)})
	}
	if err != nil {
		return err
	}
	return doomErr
}
