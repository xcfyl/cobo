package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	if tool.Spec().Effect == ReadOnly {
		return true
	}
	parallel, ok := tool.(Parallelizable)
	return ok && parallel.CanParallel(args)
}

func validCallArgs(args json.RawMessage) bool {
	args = bytes.TrimSpace(args)
	return len(args) > 0 && args[0] == '{' && json.Valid(args)
}

// calls prepares each call through the same policy path. Only the scheduling
// of prepared calls varies, and results always commit in model order.
func (r *runner) calls(ctx context.Context, open []CallState) (string, error) {
	if len(open) == 0 {
		return "", nil
	}
	batch := make([]preparedCall, 0, min(r.cfg.MaxParallel, len(open)))
	flush := func() error {
		err := r.runBatch(ctx, batch)
		batch = batch[:0]
		return err
	}
	for i, state := range open {
		tool, _ := r.Tools.Lookup(state.Call.Name)
		if len(batch) > 0 && !mayJoinBatch(state, tool) {
			if err := flush(); err != nil {
				return "", err
			}
		}
		if len(batch) == 0 {
			if skipped, err := r.skipForSteering(ctx, open[i:]); skipped || err != nil {
				return "", err
			}
		}
		plan, err := r.prepareCall(ctx, state, tool)
		parallel := r.cfg.MaxParallel > 1 && err == nil && plan.action == executeCall && isParallelSafe(plan.tool, plan.call.Args)
		if len(batch) > 0 && !parallel {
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
		if err != nil {
			return "", err
		}
		switch plan.action {
		case executeCall:
			batch = append(batch, plan)
			if !parallel || len(batch) == r.cfg.MaxParallel {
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
func mayJoinBatch(state CallState, tool Tool) bool {
	if tool == nil || state.Status != Pending && state.Status != Answered {
		return false
	}
	args := state.Call.Args
	if len(state.EffectiveArgs) != 0 {
		args = state.EffectiveArgs
	}
	return isParallelSafe(tool, args)
}

func (r *runner) skipForSteering(ctx context.Context, remaining []CallState) (bool, error) {
	state := remaining[0].Status
	if ctx.Err() != nil || state != Pending && state != Answered {
		return false, nil
	}
	checker, ok := r.Recorder.(SteeringChecker)
	if !ok {
		return false, nil
	}
	steering, err := checker.HasSteering()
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
		return plan.finish(Invalid, "Invalid arguments. Supply a complete JSON object."), nil
	}
	approved := state.Status == Answered
	if approved && (state.Answer == nil || !state.Answer.Approve) {
		text := "The user declined this call."
		if state.Answer != nil && strings.TrimSpace(state.Answer.Note) != "" {
			text += " Note from the user: " + state.Answer.Note
		}
		return plan.finish(Denied, text), nil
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
