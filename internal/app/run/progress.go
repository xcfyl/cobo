package run

import (
	"strings"
	"sync"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
)

// streamProgress owns the buffers for one response. Strings already sent to a
// reader remain valid when more text arrives or a new response resets the buffers.
type streamProgress struct {
	mu   sync.RWMutex
	refs int // guarded by Service.progress, which never remains held during I/O
	Partial
	text      strings.Builder
	reasoning strings.Builder
}

// acquireProgress keeps the per-stream lock alive while a reader or writer uses it.
func (s *Service) acquireProgress(key string) *streamProgress {
	s.progress.Lock()
	defer s.progress.Unlock()
	p := s.partials[key]
	if p == nil {
		p = &streamProgress{}
		s.partials[key] = p
	}
	p.refs++
	return p
}

func (s *Service) releaseProgress(key string, p *streamProgress) {
	s.progress.Lock()
	defer s.progress.Unlock()
	p.refs--
	// With no users, the last release can discard an empty stream safely.
	if p.refs == 0 && p.Revision == 0 {
		delete(s.partials, key)
	}
}

func (s *Service) Partial(key string) Partial {
	p := s.acquireProgress(key)
	defer s.releaseProgress(key, p)
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.Partial
}

// WithSessionProgressRLock pairs a history read with the transient state of the
// same stream, without blocking other sessions' progress while storage is read.
func (s *Service) WithSessionProgressRLock(key string, read func(Partial)) {
	p := s.acquireProgress(key)
	defer s.releaseProgress(key, p)
	p.mu.RLock()
	defer p.mu.RUnlock()
	read(p.Partial)
}

func (p *streamProgress) reset(next Partial) {
	next.Revision = p.Revision + 1
	p.Partial = next
	p.text.Reset()
	p.reasoning.Reset()
}

func (p *streamProgress) append(delta agent.ModelDelta) bool {
	const maxPartialBytes = 128000
	buffer, output := &p.text, &p.Text
	if delta.Reasoning {
		buffer, output = &p.reasoning, &p.Reasoning
	}
	if delta.Text == "" || len(delta.Text) > maxPartialBytes-buffer.Len() {
		return false
	}
	buffer.WriteString(delta.Text)
	*output = buffer.String()
	return true
}

func (s *Service) observeProgress(key, runID string, ev agent.Event) {
	p := s.acquireProgress(key)
	defer s.releaseProgress(key, p)
	p.mu.Lock()
	defer p.mu.Unlock()
	switch e := ev.(type) {
	case agent.ModelRequest:
		p.reset(Partial{RunID: runID, Phase: "requesting", Attempt: e.Attempt})
	case agent.ModelDelta:
		if !p.append(e) {
			return
		}
		p.RunID = runID
		p.Phase = "streaming"
		p.RetryAt = ""
		p.Revision++
	case agent.ModelRetry:
		p.reset(Partial{
			RunID:   runID,
			Phase:   "retrying",
			Attempt: e.Attempt,
			RetryAt: time.Now().Add(e.Delay).UTC().Format(time.RFC3339),
		})
	case agent.Compacting:
		p.reset(Partial{RunID: runID, Phase: "compacting"})
	default:
		return
	}
	s.notifyProgress(key)
}

func (s *Service) clearPartialLocked(key string, p *streamProgress) {
	p.reset(Partial{})
	s.notifyProgress(key)
}

func (s *Service) notifyProgress(key string) {
	if s.progressEvents != nil {
		s.progressEvents.NotifyEvents(key)
	}
}
