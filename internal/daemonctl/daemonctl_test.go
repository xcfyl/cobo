package daemonctl

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/protocol"
)

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInspectStalenessAndActiveRunShutdownProtection(t *testing.T) {
	home := t.TempDir()
	tok := strings.Repeat("a", 64)
	var active atomic.Int32
	active.Store(1)
	var shutdownCalled atomic.Bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/daemon/health":
			_ = json.NewEncoder(w).Encode(Health{
				Ready:      true,
				Version:    "v0.1.15",
				Commit:     "1234567",
				PID:        999999, // intentionally unused PID; HTTP shutdown is primary
				StartedAt:  time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339),
				Binary:     "/old/path/cobod",
				ActiveRuns: int(active.Load()),
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/daemon/shutdown":
			force := r.URL.Query().Get("force") == "1"
			if n := int(active.Load()); n > 0 && !force {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":      "active runs in progress",
					"activeRuns": n,
				})
				return
			}
			shutdownCalled.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"stopping": true})
			go func() {
				time.Sleep(10 * time.Millisecond)
				srv.Close()
			}()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeJSONFile(t, filepath.Join(home, "endpoint.json"), Endpoint{
		URL:         srv.URL,
		Token:       tok,
		PID:         999999,
		Version:     "v0.1.15",
		Commit:      "1234567",
		Binary:      "/old/path/cobod",
		BinaryMtime: 12345,
		StartedAt:   time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339),
	})

	// 1) Inspect detects version mismatch against v0.1.16 client.
	st := Inspect(context.Background(), home, "v0.1.16")
	if !st.Running || !st.Healthy || !st.Stale {
		t.Fatalf("expected running, healthy, stale status, got %+v", st)
	}
	if st.Health.ActiveRuns != 1 {
		t.Fatalf("expected ActiveRuns=1, got %d", st.Health.ActiveRuns)
	}

	// 2) EnsureStarted MUST NOT kill a stale daemon while active runs are in flight.
	ens, err := EnsureStarted(context.Background(), home, "v0.1.16", false)
	if err != nil {
		t.Fatalf("EnsureStarted: %v", err)
	}
	if !ens.StaleSkippedActive || ens.ActiveRuns != 1 || shutdownCalled.Load() {
		t.Fatalf("expected active stale daemon preserved, got %+v shutdownCalled=%v", ens, shutdownCalled.Load())
	}

	// 3) Graceful Stop without --force rejects with *ActiveRunsError.
	if _, err := Stop(context.Background(), home, StopOptions{}); err == nil {
		t.Fatal("expected ActiveRunsError when stopping with active run")
	} else {
		var ae *ActiveRunsError
		if !errors.As(err, &ae) || ae.ActiveRuns != 1 {
			t.Fatalf("expected *ActiveRunsError{ActiveRuns:1}, got %T %v", err, err)
		}
	}

	// 4) Clear active runs -> graceful HTTP Stop succeeds cleanly.
	active.Store(0)
	res, err := Stop(context.Background(), home, StopOptions{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Stop idle daemon: %v", err)
	}
	if !res.WasRunning || res.Method != "http" || !shutdownCalled.Load() {
		t.Fatalf("unexpected stop result: %+v shutdownCalled=%v", res, shutdownCalled.Load())
	}
}

func TestInspectLegacyDaemonDetectionAndTailLog(t *testing.T) {
	home := t.TempDir()
	tok := strings.Repeat("b", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/daemon/health" {
			_ = json.NewEncoder(w).Encode(map[string]bool{"ready": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	// Legacy endpoint.json with only url + token.
	writeJSONFile(t, filepath.Join(home, "endpoint.json"), map[string]string{
		"url":   srv.URL,
		"token": tok,
	})
	st := Inspect(context.Background(), home, "v0.1.16")
	if !st.Healthy || !st.Stale || !st.Legacy {
		t.Fatalf("expected healthy stale legacy status, got %+v", st)
	}

	// TailLog returns only trailing lines cleanly.
	logFile := filepath.Join(home, "cobod.log")
	if err := os.WriteFile(logFile, []byte("line1\nline2\nline3\nline4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gotPath, lines, err := TailLog(home, 2)
	if err != nil || gotPath != logFile {
		t.Fatalf("TailLog: path=%q err=%v", gotPath, err)
	}
	if len(lines) != 2 || lines[0] != "line3" || lines[1] != "line4" {
		t.Fatalf("unexpected tail lines: %#v", lines)
	}
}

func TestInspectAndEnsureStartedReportProtocolMismatch(t *testing.T) {
	home := t.TempDir()
	tok := strings.Repeat("c", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(protocol.HeaderProtocol, "1")
		w.Header().Set(protocol.HeaderSchema, "old123456789")
		w.Header().Set(protocol.HeaderVersion, "0.1.15")
		http.NotFound(w, r)
	}))
	defer srv.Close()

	writeJSONFile(t, filepath.Join(home, "endpoint.json"), map[string]any{
		"url":   srv.URL,
		"token": tok,
	})
	st := Inspect(context.Background(), home, "0.1.17")
	if !st.Running || st.Healthy || !st.Stale || st.ProtocolMismatch == nil {
		t.Fatalf("expected running protocol-mismatch status, got %+v", st)
	}
	if st.ProtocolMismatch.Kind != protocol.MismatchServerOutdated {
		t.Fatalf("expected MismatchServerOutdated, got %+v", st.ProtocolMismatch)
	}

	ens, err := EnsureStarted(context.Background(), home, "0.1.17", false)
	if err != nil {
		t.Fatalf("EnsureStarted unexpected err: %v", err)
	}
	if ens.ProtocolMismatch == nil || ens.ProtocolMismatch.Kind != protocol.MismatchServerOutdated {
		t.Fatalf("expected EnsureStarted to surface ProtocolMismatch instead of spawning duplicate daemon, got %+v", ens)
	}
}
