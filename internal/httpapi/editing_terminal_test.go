package httpapi_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/app"
)

// TestM3DevServerTerminalVerifyAndZeroOrphanCleanup verifies the M3 PTY
// acceptance criterion:
//   - Start a local HTTP server in a persistent terminal session during a Run
//   - Query the live HTTP server with a separate run_command in the same Run
//   - When the Run ends (without explicit close_terminal), the server process
//     group is automatically reaped with zero orphan processes left behind.
func TestM3DevServerTerminalVerifyAndZeroOrphanCleanup(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node unavailable")
	}
	ws := t.TempDir()
	serverJS := `
const fs = require('node:fs');
const http = require('node:http');
fs.writeFileSync('server.pid', String(process.pid));
const srv = http.createServer((req, res) => {
  res.writeHead(200, {'Content-Type': 'text/plain'});
  res.end('ok-from-dev-server');
});
srv.listen(0, '127.0.0.1', () => {
  const {port} = srv.address();
  fs.writeFileSync('server.port', String(port));
  console.log('LISTENING:' + port);
});
`
	if err := os.WriteFile(filepath.Join(ws, "server.js"), []byte(serverJS), 0644); err != nil {
		t.Fatal(err)
	}

	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			streamCall(w, "start_terminal", `{"program":"node","args":["server.js"]}`)
		case 2:
			// Wait for server.port to exist and verify HTTP endpoint via run_command.
			verifyScript := `
const fs = require('node:fs');
async function main() {
  for (let i = 0; i < 60; i++) {
    if (fs.existsSync('server.port')) break;
    await new Promise(r => setTimeout(r, 50));
  }
  const port = fs.readFileSync('server.port', 'utf8').trim();
  const resp = await fetch('http://127.0.0.1:' + port + '/health');
  console.log(await resp.text());
}
main();
`
			args, _ := json.Marshal(map[string]any{"command": "node <<'EOF'\n" + verifyScript + "\nEOF"})
			streamCall(w, "shell", string(args))
		case 3:
			if !strings.Contains(body, "ok-from-dev-server") {
				t.Errorf("verification command did not receive dev server response: %s", body)
			}
			// Finish WITHOUT calling close_terminal so Environment.Cleanup must reap the process group!
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"dev server verified\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected turn %d", turn.Load())
		}
	}))
	defer cloud.Close()

	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"sandbox.allowNetwork": true},
	}, nil)
	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": profile.ID}, &sess)
	base := "/sessions/" + sess.ID

	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "srv-1", "input": "start server and verify"}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" || len(snap.Tools) != 2 {
		t.Fatalf("unexpected run state: runs=%+v tools=%+v", snap.Runs, snap.Tools)
	}

	rawPID, err := os.ReadFile(filepath.Join(ws, "server.pid"))
	if err != nil {
		t.Fatalf("server.pid not written: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid server.pid %q", rawPID)
	}
	if runtime.GOOS == "linux" {
		// The PID in server.pid is local to the sandbox's PID namespace.
		port, err := os.ReadFile(filepath.Join(ws, "server.port"))
		if err != nil {
			t.Fatal(err)
		}
		addr := net.JoinHostPort("127.0.0.1", strings.TrimSpace(string(port)))
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
			if err != nil {
				return
			}
			_ = conn.Close()
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("dev server at %s outlived the Run", addr)
	}
	// Verify server process was cleanly reaped after Run ended!
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("dev server process %d outlived the Run as an orphan", pid)
}

// TestM3ApplyPatchStaleReadMultimodalFilesAndSessionLifecycle verifies:
// - apply_patch multi-file edits + stale-read protection
// - multimodal PNG attachment + @file workspace file lookup
// - session search, rename, and archive lifecycle
func TestM3ApplyPatchStaleReadMultimodalFilesAndSessionLifecycle(t *testing.T) {
	ws := t.TempDir()
	// Minimal valid 1x1 PNG bytes.
	pngBytes, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "ui-bug.png"), pngBytes, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package demo\n\nconst A = 1\nconst B = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			// Verify multimodal image attachment reached the provider!
			if !strings.Contains(body, `"type":"image_url"`) || !strings.Contains(body, "data:image/png;base64,") {
				t.Errorf("multimodal image missing in provider request: %s", body)
			}
			streamCall(w, "read_file", `{"path":"a.go"}`)
		case 2:
			// Externally modify a.go between read_file and apply_patch to trigger stale-read!
			_ = os.WriteFile(filepath.Join(ws, "a.go"), []byte("package demo\n\nconst A = 1\nconst B = 99\n"), 0644)
			streamCall(w, "apply_patch", `{"files":[{"path":"a.go","hunks":[{"old":"const A = 1","new":"const A = 10"}]}]}`)
		case 3:
			if !strings.Contains(body, "stale read") {
				t.Errorf("expected stale read feedback in model history: %s", body)
			}
			// Re-read after stale read.
			streamCall(w, "read_file", `{"path":"a.go"}`)
		case 4:
			// Now apply multi-file, multi-hunk patch cleanly.
			streamCall(w, "apply_patch", `{"files":[{"path":"a.go","hunks":[{"old":"const A = 1","new":"const A = 10"},{"old":"const B = 99","new":"const B = 20"}]},{"path":"b.go","create":true,"content":"package demo\n"}]}`)
		case 5:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"patched after rereading\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected turn %d", turn.Load())
		}
	}))
	defer cloud.Close()

	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()
	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "vision",
	}}, &profile)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "title": "initial-title", "profileId": profile.ID}, &sess)
	base := "/sessions/" + sess.ID

	// Workspace file search endpoint for @file autocomplete.
	var files []string
	call(t, api.URL, "GET", base+"/files?q=ui-bug", nil, &files)
	if len(files) == 0 || files[0] != "ui-bug.png" {
		t.Fatalf("session files query = %v, want ui-bug.png", files)
	}

	// Submit multimodal prompt with image attachment + @file reference.
	call(t, api.URL, "POST", base+"/runs", map[string]any{
		"submissionId": "mm-1",
		"input":        "Check @a.go and the screenshot @ui-bug.png",
		"attachments":  []map[string]string{{"path": "ui-bug.png"}},
	}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("run failed: %+v", snap.Runs[0])
	}
	if len(snap.Messages[0].Attachments) != 1 || snap.Messages[0].Attachments[0].MimeType != "image/png" {
		t.Fatalf("user attachment not persisted: %+v", snap.Messages[0])
	}
	gotA, _ := os.ReadFile(filepath.Join(ws, "a.go"))
	if !bytes.Contains(gotA, []byte("const A = 10")) || !bytes.Contains(gotA, []byte("const B = 20")) {
		t.Fatalf("a.go patch not applied: %q", gotA)
	}
	if _, err := os.Stat(filepath.Join(ws, "b.go")); err != nil {
		t.Fatalf("b.go not created by apply_patch: %v", err)
	}

	// Session rename, search, and archive lifecycle.
	var renamed app.Session
	call(t, api.URL, "PATCH", base, map[string]any{"title": "UI Bug Investigation"}, &renamed)
	if renamed.Title != "UI Bug Investigation" {
		t.Fatalf("renamed = %+v", renamed)
	}
	var searched []app.Session
	call(t, api.URL, "GET", "/sessions?q=investigation", nil, &searched)
	if len(searched) != 1 || searched[0].ID != sess.ID {
		t.Fatalf("search result = %+v", searched)
	}
	var archived app.Session
	call(t, api.URL, "PATCH", base, map[string]any{"archived": true}, &archived)
	if !archived.Archived {
		t.Fatalf("archived = %+v", archived)
	}
	var activeList []app.Session
	call(t, api.URL, "GET", "/sessions", nil, &activeList)
	if len(activeList) != 0 {
		t.Fatalf("archived session should be hidden from default list: %+v", activeList)
	}
	var archivedList []app.Session
	call(t, api.URL, "GET", "/sessions?archived=true", nil, &archivedList)
	if len(archivedList) != 1 || archivedList[0].ID != sess.ID {
		t.Fatalf("archived list = %+v", archivedList)
	}
}
