package run

import (
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/model"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func (s *Service) SetMaxWorkers(n int) {
	if n < 1 {
		n = 1
	}
	if n > 32 {
		n = 32
	}
	s.gate.Lock()
	s.maxWorkers = n
	s.gate.Unlock()
	s.wakeWorker()
}

func (s *Service) wakeWorker() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func canonicalWorkspace(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Clean(dir)
}

// ReserveWorkspace keeps filesystem operations mutually exclusive with active
// runs, new submissions, and claims for the same canonical workspace.
func (s *Service) ReserveWorkspace(workspace string) (func(), error) {
	key := canonicalWorkspace(workspace)
	s.gate.Lock()
	defer s.gate.Unlock()
	_, reserved := s.reservations[key]
	if reserved || s.busyWorkspaces[key] != "" {
		return nil, ErrConflict
	}
	s.reservations[key] = struct{}{}
	return func() {
		s.gate.Lock()
		delete(s.reservations, key)
		s.gate.Unlock()
		s.wakeWorker()
	}, nil
}

func (s *Service) Worker(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()

	for ctx.Err() == nil {
		for ctx.Err() == nil {
			s.gate.Lock()
			if len(s.active) >= s.maxWorkers {
				s.gate.Unlock()
				break
			}
			exclude := make([]string, 0, len(s.busyWorkspaces)+len(s.reservations))
			for ws := range s.busyWorkspaces {
				exclude = append(exclude, ws)
			}
			for ws := range s.reservations {
				exclude = append(exclude, ws)
			}
			job, err := s.runs.Claim(exclude)
			if errors.Is(err, model.ErrNotFound) {
				job, err = s.subagents.ClaimSubagent(exclude)
			}
			if err != nil {
				s.gate.Unlock()
				if !errors.Is(err, model.ErrNotFound) {
					slog.Error("claim run", "error", err)
				}
				break
			}
			runCtx, cancel := context.WithCancelCause(context.Background())
			stopBridge := context.AfterFunc(ctx, func() { cancel(agent.ErrShutdown) })
			wsKey := canonicalWorkspace(job.Workspace)
			s.active[job.ID] = activeRun{
				sessionID: job.SessionID,
				workspace: wsKey,
				cancel:    cancel,
			}
			if wsKey != "" {
				s.busyWorkspaces[wsKey] = job.ID
			}
			s.gate.Unlock()

			wg.Add(1)
			go func(job Job, runCtx context.Context, cancel context.CancelCauseFunc, stopBridge func() bool, wsKey string) {
				defer wg.Done()
				defer s.wakeWorker()
				var outcome agent.Outcome
				var hooks LifecycleHooks
				var runErr error
				if job.Subagent == nil {
					outcome, hooks, runErr = s.execute(runCtx, job)
				} else {
					s.resumeSubagent(runCtx, job)
				}
				stopBridge()

				s.gate.Lock()
				wasCancelled := runCtx.Err() != nil
				cancel(nil)
				delete(s.active, job.ID)
				s.gate.Unlock()

				if job.Subagent == nil {
					finalState, finalDetail := s.finalizeRun(ctx, job, outcome, runErr, wasCancelled)
					if hooks != nil && finalState != "" {
						hooks.OnRunFinish(context.Background(), job.SessionID, job.ID, finalState, finalDetail)
					}
				}

				s.gate.Lock()
				if wsKey != "" && s.busyWorkspaces[wsKey] == job.ID {
					delete(s.busyWorkspaces, wsKey)
				}
				s.gate.Unlock()
			}(job, runCtx, cancel, stopBridge, wsKey)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
	}
}

func (s *Service) finalizeRun(ctx context.Context, job Job, outcome agent.Outcome, runErr error, wasCancelled bool) (string, string) {
	p := s.acquireProgress(job.SessionID)
	defer s.releaseProgress(job.SessionID, p)
	p.mu.Lock()
	defer p.mu.Unlock()
	s.clearPartialLocked(job.SessionID, p)
	switch {
	case ctx.Err() != nil || errors.Is(runErr, agent.ErrShutdown):
		// Daemon is shutting down; leave run state intact so Recover resumes it on restart.
		return "", ""
	case runErr == nil && outcome.Kind == agent.Paused:
		if !wasCancelled {
			return "", ""
		}
		if _, err := s.runs.CancelQueuedOrWaiting(job.ID); err != nil {
			slog.Error("cancel paused run", "run", job.ID, "error", err)
			return "", ""
		}
		return "cancelled", ""
	default:
		state, detail := "completed", ""
		var interrupt interruptError
		switch {
		case wasCancelled:
			state = "cancelled"
		case errors.As(runErr, &interrupt):
			state, detail = "interrupted", interrupt.Error()
		case runErr != nil:
			state, detail = "failed", runErr.Error()
		}
		if err := s.runs.Finish(job.Run, state, detail); err != nil {
			slog.Error("finalize run", "run", job.ID, "error", err)
			return "", ""
		}
		return state, detail
	}
}
