package run

import (
	"cobo.local/agent/internal/agent"
	"context"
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
	key := j.r.SessionID
	p := j.s.acquireProgress(key)
	defer j.s.releaseProgress(key, p)
	p.mu.Lock()
	defer p.mu.Unlock()
	n, err := j.s.records.Reply(j.r, m)
	if err == nil {
		j.s.clearPartialLocked(key, p)
		j.turn++
		j.lastSeq = n
	}
	return n, err
}

func (j *journal) Begin(c agent.Call) error {
	if j.mode != "read-only" && j.tools != nil && j.lastSeq > 0 && j.snapshotted != j.lastSeq {
		if tool, ok := j.tools.Lookup(c.Name); ok && tool.Spec().Effect != agent.ReadOnly {
			prev, err := j.s.checkpoints.LatestUndoManifest(j.r.SessionID)
			if err != nil {
				return err
			}
			manifest, err := j.s.tools.CaptureSnapshot(j.workspace, prev, j.s.checkpoints)
			if err != nil {
				return err
			}
			if err := j.s.checkpoints.SaveUndoCheckpoint(j.r, j.turn, j.lastSeq, manifest); err != nil {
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
		_ = j.s.accounting.SaveTokenRatio(j.r.SessionID, fin.Ratio)
	}
	j.s.observeProgress(j.r.SessionID, j.r.ID, ev)
}
