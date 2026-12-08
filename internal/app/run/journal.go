package run

import (
	"cobo.local/agent/internal/agent"
	"context"
	"time"
)

type journal struct {
	s           *Service
	r           Run
	workspace   string
	mode        string
	tools       *agent.Toolset
	hooks       LifecycleHooks
	turn        int
	lastSeq     int64
	snapshotted int64
}

func (j *journal) TakeInputs() ([]agent.Entry, error) {
	return j.s.records.TakeInputs(j.r)
}

func (j *journal) HasSteering() (bool, error) {
	return j.s.records.HasSteering(j.r)
}

func (j *journal) Reply(m agent.Message) (int64, error) {
	j.s.progress.Lock()
	defer j.s.progress.Unlock()
	n, err := j.s.records.Reply(j.r, m)
	if err == nil {
		cur := j.s.partials[j.r.SessionID]
		j.s.partials[j.r.SessionID] = Partial{Revision: cur.Revision + 1}
		j.turn++
		j.lastSeq = n
	}
	return n, err
}

func (j *journal) Begin(c agent.Call) error {
	if j.mode != "read-only" && j.tools != nil && j.lastSeq > 0 && j.snapshotted != j.lastSeq {
		if tool, ok := j.tools.Lookup(c.Name); ok && tool.Spec().Effect != agent.ReadOnly {
			prev, err := j.s.runs.LatestUndoManifest(j.r.SessionID)
			if err != nil {
				return err
			}
			manifest, err := j.s.tools.CaptureSnapshot(j.workspace, prev, j.s.runs)
			if err != nil {
				return err
			}
			if err := j.s.runs.SaveUndoCheckpoint(j.r, j.turn, j.lastSeq, manifest); err != nil {
				return err
			}
			j.snapshotted = j.lastSeq
		}
	}
	return j.s.records.Begin(j.r, c)
}

func (j *journal) Output(c agent.Call, chunks []agent.OutputChunk, truncated bool) error {
	return j.s.records.Output(j.r, ToolOutput{CallID: c.ID, Chunks: chunks, Truncated: truncated})
}

func (j *journal) Finish(c agent.Call, res agent.Result) (int64, error) {
	return j.s.records.FinishCall(j.r, c, res)
}

func (j *journal) Await(c agent.Call, req agent.ApprovalRequest) (string, error) {
	return j.s.records.Await(j.r, c, req)
}

func (j *journal) Compact(cp agent.Checkpoint, stats agent.CompactStats) error {
	err := j.s.records.Compact(j.r, cp, stats)
	if err == nil && j.hooks != nil {
		j.hooks.OnCompaction(context.Background(), j.r.SessionID, j.r.ID, cp, stats)
	}
	return err
}

func (j *journal) observe(ev agent.Event) {
	if fin, ok := ev.(agent.ModelFinished); ok && fin.Ratio >= 0.5 && fin.Ratio <= 2.0 {
		_ = j.s.runs.SaveTokenRatio(j.r.SessionID, fin.Ratio)
	}
	j.s.observeProgress(j.r.SessionID, j.r.ID, ev)
}

func (s *Service) observeProgress(key, runID string, ev agent.Event) {
	s.progress.Lock()
	defer s.progress.Unlock()
	p := s.partials[key]
	switch e := ev.(type) {
	case agent.ModelRequest:
		p = Partial{
			RunID:    runID,
			Phase:    "requesting",
			Attempt:  e.Attempt,
			Revision: p.Revision + 1,
		}
	case agent.ModelDelta:
		if e.Text == "" {
			return
		}
		if e.Reasoning {
			if len(p.Reasoning)+len(e.Text) > 128000 {
				return
			}
			p.Reasoning += e.Text
		} else {
			if len(p.Text)+len(e.Text) > 128000 {
				return
			}
			p.Text += e.Text
		}
		p.RunID = runID
		p.Phase = "streaming"
		p.RetryAt = ""
		p.Revision++
	case agent.ModelRetry:
		p = Partial{
			RunID:    runID,
			Phase:    "retrying",
			Attempt:  e.Attempt,
			RetryAt:  time.Now().Add(e.Delay).UTC().Format(time.RFC3339),
			Revision: p.Revision + 1,
		}
	case agent.Compacting:
		p = Partial{
			RunID:    runID,
			Phase:    "compacting",
			Revision: p.Revision + 1,
		}
	default:
		return
	}
	s.partials[key] = p
}
