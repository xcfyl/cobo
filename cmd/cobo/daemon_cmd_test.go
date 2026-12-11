package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/daemonctl"
)

func TestCLIDaemonStatusStopAndLogs(t *testing.T) {
	home := t.TempDir()

	// 1) Stopped daemon -> exit code 5 (ExitDaemon).
	var out, errBuf bytes.Buffer
	code := runCLI(context.Background(), []string{"daemon", "status", "--home", home}, strings.NewReader(""), &out, &errBuf)
	if code != ExitDaemon || !strings.Contains(out.String(), "stopped") {
		t.Fatalf("expected ExitDaemon + stopped, got code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 2) Running daemon -> status + status --json + logs + stop.
	tok := strings.Repeat("c", 64)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/daemon/health":
			_ = json.NewEncoder(w).Encode(daemonctl.Health{
				Ready:      true,
				Version:    "v0.1.16",
				Commit:     "abcdef1234",
				PID:        999998,
				StartedAt:  time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339),
				Binary:     "/usr/local/bin/cobod",
				ActiveRuns: 0,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/daemon/shutdown":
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

	epRaw, _ := json.Marshal(daemonctl.Endpoint{
		URL:       srv.URL,
		Token:     tok,
		PID:       999998,
		Version:   "v0.1.16",
		Commit:    "abcdef1234",
		Binary:    "/usr/local/bin/cobod",
		StartedAt: time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339),
	})
	if err := os.WriteFile(filepath.Join(home, "endpoint.json"), epRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "cobod.log"), []byte("boot\nready\npatched\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errBuf.Reset()
	code = runCLI(context.Background(), []string{"daemon", "status", "--home", home, "--json"}, strings.NewReader(""), &out, &errBuf)
	if code != ExitCompleted {
		t.Fatalf("daemon status --json failed: code=%d err=%q", code, errBuf.String())
	}
	var st daemonctl.Status
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || !st.Healthy || st.Endpoint.Version != "v0.1.16" {
		t.Fatalf("unexpected daemon status json: %q err=%v", out.String(), err)
	}

	out.Reset()
	errBuf.Reset()
	code = runCLI(context.Background(), []string{"daemon", "logs", "--home", home, "-n", "2"}, strings.NewReader(""), &out, &errBuf)
	if code != ExitCompleted || strings.TrimSpace(out.String()) != "ready\npatched" {
		t.Fatalf("unexpected daemon logs output: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runCLI(context.Background(), []string{"daemon", "stop", "--home", home}, strings.NewReader(""), &out, &errBuf)
	if code != ExitCompleted || !strings.Contains(out.String(), "stopped cobod") {
		t.Fatalf("unexpected daemon stop output: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
}
