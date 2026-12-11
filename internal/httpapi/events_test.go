package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xcfyl/cobo/internal/app"
)

func TestEventStreamWaitsForChangesAndReplaysBeforePartial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/events?after=10", nil)
		response := httptest.NewRecorder()
		updates := make(chan struct{}, 1)
		done := make(chan struct{})
		var mu sync.Mutex
		var reads int
		var subscribed bool
		var cursor int64
		var latest app.Partial
		state := func() (bool, int, int64) {
			mu.Lock()
			defer mu.Unlock()
			return subscribed, reads, cursor
		}
		publish := func(partial app.Partial) {
			mu.Lock()
			latest = partial
			mu.Unlock()
			updates <- struct{}{}
		}
		go func() {
			defer close(done)
			serveEvents(response, req, func() error { return nil }, func() (<-chan struct{}, func()) {
				mu.Lock()
				subscribed = true
				mu.Unlock()
				return updates, func() {}
			}, func(after int64) ([]app.Event, app.Partial, error) {
				mu.Lock()
				defer mu.Unlock()
				reads++
				cursor = after
				if after < 11 && latest.Revision != 0 {
					return []app.Event{{ID: 11, Type: "run.started"}}, latest, nil
				}
				return nil, latest, nil
			})
		}()
		synctest.Wait()
		time.Sleep(300 * time.Millisecond)
		synctest.Wait()
		if subscribed, reads, cursor := state(); !subscribed || reads != 1 || cursor != 10 {
			t.Fatalf("idle stream subscribed=%v reads=%d cursor=%d", subscribed, reads, cursor)
		}

		publish(app.Partial{Revision: 1, Text: "first"})
		synctest.Wait()
		if _, reads, _ := state(); reads != 2 {
			t.Fatalf("an idle stream should read immediately on wakeup, got %d reads", reads)
		}
		publish(app.Partial{Revision: 2, Text: "first second"})
		synctest.Wait()
		if _, reads, _ := state(); reads != 2 {
			t.Fatalf("burst should be batched, got %d reads", reads)
		}
		time.Sleep(20 * time.Millisecond)
		synctest.Wait()
		if _, reads, cursor := state(); reads != 3 || cursor != 11 {
			t.Fatalf("stream did not read from the persisted cursor, reads=%d cursor=%d", reads, cursor)
		}
		cancel()
		<-done
		body := response.Body.String()
		persisted, partial := strings.Index(body, "id: 11\n"), strings.Index(body, "event: partial\n")
		if persisted < 0 || partial < persisted || !strings.Contains(body, `"text":"first second"`) {
			t.Fatalf("unexpected event stream: %q", body)
		}
	})
}
