package run

import (
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
)

func TestHistoryReadDoesNotBlockAnotherSessionProgress(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, nil)
	reading := make(chan struct{})
	release := make(chan struct{})
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		s.WithSessionProgressRLock("large-history", func(Partial) {
			close(reading)
			<-release
		})
	}()
	<-reading
	defer func() {
		close(release)
		<-readDone
	}()
	fast := make(chan Partial, 1)
	go func() {
		s.observeProgress("another-session", "live", agent.ModelDelta{Text: "still streaming"})
		fast <- s.Partial("another-session")
	}()
	select {
	case progress := <-fast:
		if progress.Text != "still streaming" {
			t.Fatalf("unexpected progress: %+v", progress)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a history read blocked progress in another session")
	}
}

func TestStreamProgressKeepsEarlierSnapshotsAndResetsOnRetry(t *testing.T) {
	s := New(nil, nil, nil, nil, nil, nil)
	s.observeProgress("session", "run", agent.ModelRequest{Attempt: 1})
	s.observeProgress("session", "run", agent.ModelDelta{Text: "reason", Reasoning: true})
	s.observeProgress("session", "run", agent.ModelDelta{Text: "answer"})
	first := s.Partial("session")
	s.observeProgress("session", "run", agent.ModelDelta{Text: " more"})
	s.observeProgress("session", "run", agent.ModelDelta{Text: strings.Repeat("x", 128000)})
	second := s.Partial("session")
	if second.Text != "answer more" || second.Reasoning != "reason" || second.Revision != first.Revision+1 {
		t.Fatalf("unexpected partial after append and oversize delta: %+v", second)
	}
	s.observeProgress("session", "run", agent.ModelRetry{Attempt: 2})
	s.observeProgress("session", "run", agent.ModelDelta{Text: "another answer"})
	next := s.Partial("session")
	if next.Text != "another answer" || next.Reasoning != "" || next.Revision != second.Revision+2 {
		t.Fatalf("retry did not reset the response: %+v", next)
	}
	if first.Text != "answer" || first.Reasoning != "reason" || second.Text != "answer more" {
		t.Fatal("appending or resetting changed a returned snapshot")
	}
}
