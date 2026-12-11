package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/xcfyl/cobo/internal/agent"
)

func TestCaptureBoundsEachStreamAndPreservesSplitUTF8(t *testing.T) {
	capture := &commandCapture{}
	stdout := &captureWriter{capture: capture, stream: capturedStream{name: agent.Stdout}}
	stderr := &captureWriter{capture: capture, stream: capturedStream{name: agent.Stderr}}
	character := []byte("中")
	_, _ = stdout.Write(character[:1])
	_, _ = stdout.Write(character[1:])
	_, _ = stdout.Write([]byte(strings.Repeat("文", outputLimitPerStream)))
	_, _ = stderr.Write([]byte("stderr remains visible\n"))
	var stored []agent.OutputChunk
	if err := capture.flush(func(chunks []agent.OutputChunk, truncated bool) error {
		if !truncated {
			t.Fatal("expected a truncation event")
		}
		stored = chunks
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || !strings.HasPrefix(stored[0].Text, "中文") ||
		!utf8.ValidString(stored[0].Text) || len(stored[0].Text) > outputLimitPerStream ||
		stored[1].Stream != agent.Stderr || stored[1].Text != "stderr remains visible\n" {
		t.Fatal("capture did not retain valid text and independent stderr")
	}
}

func TestStreamCancellationAndTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gotOutput := make(chan struct{}, 1)
	result := make(chan *agent.Execution, 1)
	errs := make(chan error, 1)
	dir := t.TempDir()
	go func() {
		_, info, err := StreamCommand(ctx, dir, "sh", []string{"-c", "printf 'working\\n'; sleep 60"}, func(chunks []agent.OutputChunk, _ bool) error {
			for _, chunk := range chunks {
				if strings.Contains(chunk.Text, "working") {
					gotOutput <- struct{}{}
				}
			}
			return nil
		})
		result <- info
		errs <- err
	}()
	select {
	case <-gotOutput:
	case <-time.After(5 * time.Second):
		t.Fatal("command output did not arrive before exit")
	}
	cancel()
	select {
	case info := <-result:
		if err := <-errs; !errors.Is(err, context.Canceled) || info.Outcome != "cancelled" {
			t.Fatalf("cancellation outcome = %+v, %v", info, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled process did not stop")
	}
	deadline, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	_, info, err := StreamCommand(deadline, t.TempDir(), "sleep", []string{"10"}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || info.Outcome != "timed_out" {
		t.Fatalf("timeout outcome = %+v, %v", info, err)
	}
}

func TestCancellingCommandStopsItsChild(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := RunCommand(ctx, dir, "sh", "-c", "(sleep 2; printf stale > late.txt) & touch started.txt; wait")
		done <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "started.txt")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command did not reach its fixture")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("command cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled command did not return promptly")
	}
	time.Sleep(2100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "late.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("child process outlived cancellation: %v", err)
	}
}

func TestEnvironmentAllowlistAndSecretExclusion(t *testing.T) {
	allowed := []string{
		"CARGO_HOME", "RUSTUP_HOME", "VIRTUAL_ENV", "CONDA_PREFIX", "NVM_DIR",
		"PYENV_ROOT", "PNPM_HOME", "NPM_CONFIG_CACHE", "UV_CACHE_DIR", "PIP_CACHE_DIR",
		"NODE_OPTIONS", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "no_proxy", "DOCKER_HOST", "EDITOR", "CI",
	}
	for _, k := range allowed {
		t.Setenv(k, "val_"+k)
	}
	secrets := []string{"OPENAI_API_KEY", "AWS_SECRET", "GITHUB_TOKEN", "CUSTOM_API_KEY", "APP_SECRET", "SESSION_TOKEN"}
	for _, k := range secrets {
		t.Setenv(k, "super-secret-"+k)
	}

	env := Environment()
	envMap := make(map[string]string, len(env))
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			envMap[k] = v
		}
	}
	for _, k := range allowed {
		if envMap[k] != "val_"+k {
			t.Fatalf("expected %s to be forwarded, got %q", k, envMap[k])
		}
	}
	for _, k := range secrets {
		if _, leaked := envMap[k]; leaked {
			t.Fatalf("secret env var %s leaked into Environment()", k)
		}
	}
}

func TestFormatHeadTail(t *testing.T) {
	if got := FormatHeadTail("short text", 100, "@spill/a.log"); got != "short text" {
		t.Fatalf("short text altered: %q", got)
	}

	var b strings.Builder
	b.WriteString("HEAD_START_LINE\n")
	for i := 0; i < 400; i++ {
		b.WriteString("中文测试行-middle-payload-0123456789\n")
	}
	b.WriteString("TAIL_ERROR_STACK_TRACE\n")
	text := b.String()

	withSpill := FormatHeadTail(text, 1200, "@spill/call_42.log")
	if len(withSpill) > 1200 {
		t.Fatalf("FormatHeadTail exceeded maxBytes: %d > 1200", len(withSpill))
	}
	if !utf8.ValidString(withSpill) {
		t.Fatal("FormatHeadTail produced invalid UTF-8")
	}
	if !strings.HasPrefix(withSpill, "HEAD_START_LINE\n") || !strings.HasSuffix(withSpill, "TAIL_ERROR_STACK_TRACE\n") {
		t.Fatalf("missing head or tail:\n%s", withSpill)
	}
	if !strings.Contains(withSpill, `read_file(path="@spill/call_42.log")`) || !strings.Contains(withSpill, "402 total lines; showing head+tail") {
		t.Fatalf("unexpected spill marker:\n%s", withSpill)
	}
	// Verify ~30% head vs ~70% tail ratio (tail strictly longer than head).
	markerIdx := strings.Index(withSpill, "\n... [truncated ")
	markerEnd := strings.Index(withSpill[markerIdx+1:], "] ...\n")
	headLen := markerIdx
	tailLen := len(withSpill) - (markerIdx + 1 + markerEnd + len("] ...\n"))
	if tailLen <= headLen {
		t.Fatalf("expected tail (%d) > head (%d) for 30/70 split", tailLen, headLen)
	}

	noSpill := FormatHeadTail(text, 1200, "")
	if strings.Contains(noSpill, "read_file(") || !strings.Contains(noSpill, "showing head+tail]") {
		t.Fatalf("expected no read_file hint when spillRef empty:\n%s", noSpill)
	}
}

func TestStreamCommandHeadTailSpillAndRunCommandBounded(t *testing.T) {
	dir := t.TempDir()
	spillDir := filepath.Join(t.TempDir(), "spill")

	// Emit ~120 KiB (> 64 KiB SSE limit and > 48 KiB model buffer) with unique head and tail markers.
	script := `printf 'HEAD_MARKER_001\n'; i=0; while [ $i -lt 2500 ]; do printf 'line %04d xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\n' "$i"; i=$((i+1)); done; printf 'FATAL_TAIL_STACK_TRACE_999\n'`
	var sseBytes int
	var sseTruncated bool
	out, info, err := StreamCommandWithOptions(context.Background(), dir, "/bin/sh", []string{"-c", script}, CommandOptions{
		SpillDir: spillDir,
		CallID:   "../../call/99!",
	}, func(chunks []agent.OutputChunk, truncated bool) error {
		for _, ch := range chunks {
			sseBytes += len(ch.Text)
		}
		if truncated {
			sseTruncated = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("StreamCommandWithOptions: %v", err)
	}
	if !sseTruncated || sseBytes > outputLimitPerStream {
		t.Fatalf("expected SSE stream bounded at <=%d with truncated=true, got bytes=%d trunc=%v", outputLimitPerStream, sseBytes, sseTruncated)
	}
	if !info.Truncated {
		t.Fatal("expected info.Truncated=true")
	}
	if !strings.Contains(out, "HEAD_MARKER_001") || !strings.Contains(out, "FATAL_TAIL_STACK_TRACE_999") {
		t.Fatalf("model output dropped head or tail:\nhead=%q\ntail=%q", out[:min(200, len(out))], out[max(0, len(out)-200):])
	}
	safeName := safeSpillID("../../call/99!") + ".log"
	wantRef := "@spill/" + safeName
	if !strings.Contains(out, wantRef) {
		t.Fatalf("expected spill ref %q in marker, got:\n%s", wantRef, out)
	}
	spillPath := filepath.Join(spillDir, safeName)
	st, err := os.Stat(spillPath)
	if err != nil {
		t.Fatalf("spill file missing: %v", err)
	}
	if st.Mode().Perm() != 0600 {
		t.Fatalf("spill file mode = %o, want 0600", st.Mode().Perm())
	}
	if st.Size() < 100<<10 {
		t.Fatalf("spill file should contain full output, got %d bytes", st.Size())
	}

	// Verify Workspace.ReadFile can read the spill file via @spill/ ref.
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	if err := ws.SetSpillDir(spillDir); err != nil {
		t.Fatal(err)
	}
	tailRes, err := ws.ReadFile(wantRef, 0, 0, 2)
	if err != nil || !strings.Contains(tailRes.Text, "FATAL_TAIL_STACK_TRACE_999") {
		t.Fatalf("ReadFile(%s) tail = %+v, %v", wantRef, tailRes, err)
	}

	// Medium output (30 KiB: between 24,000 spill threshold and 48 KiB buffer) spills and emits marker.
	medScript := `printf 'MED_HEAD\n'; i=0; while [ $i -lt 600 ]; do printf 'mid %04d yyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyy\n' "$i"; i=$((i+1)); done; printf 'MED_TAIL\n'`
	medOut, _, err := StreamCommandWithOptions(context.Background(), dir, "/bin/sh", []string{"-c", medScript}, CommandOptions{
		SpillDir: spillDir,
		CallID:   "med_call",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(medOut, "@spill/med_call.log") || !strings.Contains(medOut, "MED_HEAD") || !strings.Contains(medOut, "MED_TAIL") {
		t.Fatalf("expected medium output head+tail with spill ref")
	}

	// Small output (<= 24,000 bytes) must NOT create a spill file.
	smallOut, _, err := StreamCommandWithOptions(context.Background(), dir, "/bin/sh", []string{"-c", "echo tiny"}, CommandOptions{
		SpillDir: spillDir,
		CallID:   "small_call",
	}, nil)
	if err != nil || strings.TrimSpace(smallOut) != "tiny" {
		t.Fatalf("small command = %q, %v", smallOut, err)
	}
	if _, err := os.Stat(filepath.Join(spillDir, "small_call.log")); !os.IsNotExist(err) {
		t.Fatalf("small output should not spill: %v", err)
	}

	// RunCommand bounded buffer preserves both head and tail on >48 KB output.
	runOut, err := RunCommand(context.Background(), dir, "/bin/sh", "-c", script)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(runOut, "HEAD_MARKER_001") || !strings.Contains(runOut, "FATAL_TAIL_STACK_TRACE_999") || !strings.Contains(runOut, "showing head+tail") {
		t.Fatalf("RunCommand dropped head or tail")
	}
}

func TestStreamShellWithOptions(t *testing.T) {
	ws := t.TempDir()
	sub := filepath.Join(ws, "pkg", "sub")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "file.txt"), []byte("hi\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Validation errors.
	if _, _, err := StreamShellWithOptions(context.Background(), ws, "", "   ", CommandOptions{}, nil); err == nil {
		t.Fatal("expected empty command error")
	}
	if _, _, err := StreamShellWithOptions(context.Background(), ws, "../escape", "pwd", CommandOptions{}, nil); err == nil {
		t.Fatal("expected path traversal rejection")
	}
	if _, _, err := StreamShellWithOptions(context.Background(), ws, ".git", "pwd", CommandOptions{}, nil); err == nil {
		t.Fatal("expected .git rejection")
	}
	if _, _, err := StreamShellWithOptions(context.Background(), ws, "file.txt", "pwd", CommandOptions{}, nil); err == nil {
		t.Fatal("expected non-directory cwd rejection")
	}

	// Pipeline execution from workspace-relative subdirectory.
	out, info, err := StreamShellWithOptions(context.Background(), ws, "pkg/sub", "printf 'hello\\n' | tr 'a-z' 'A-Z'; pwd", CommandOptions{}, nil)
	if err != nil || info == nil || info.Outcome != "exited" {
		t.Fatalf("StreamShellWithOptions = %q, %+v, %v", out, info, err)
	}
	if !strings.Contains(out, "HELLO") || !strings.Contains(out, filepath.Join("pkg", "sub")) {
		t.Fatalf("unexpected shell output:\n%s", out)
	}

	// Hardened Seatbelt options: HomeDir read denial, WritablePaths allowance, workspace root write from relCwd.
	if !SandboxAvailable() {
		return
	}
	coboHome := t.TempDir()
	secretFile := filepath.Join(coboHome, "credentials.json")
	if err := os.WriteFile(secretFile, []byte(`{"token":"topsecret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	extraWritable := t.TempDir()
	extraTarget := filepath.Join(extraWritable, "ok.txt")

	opts := CommandOptions{
		Sandbox:       ModeWorkspaceWrite,
		HomeDir:       coboHome,
		WritablePaths: []string{extraWritable},
	}
	out, _, err = StreamShellWithOptions(context.Background(), ws, "pkg/sub", "echo ws > ../../root_written.txt && echo ext > "+extraTarget, opts, nil)
	if strings.Contains(out, "sandbox_apply") {
		t.Skip("nested sandbox-exec disallowed by parent sandbox")
	}
	if err != nil {
		t.Fatalf("sandboxed shell write failed: %q, %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "root_written.txt")); err != nil {
		t.Fatalf("expected relative write to workspace root to succeed: %v", err)
	}
	if _, err := os.Stat(extraTarget); err != nil {
		t.Fatalf("expected write to WritablePaths to succeed: %v", err)
	}

	denyOut, denyInfo, denyErr := StreamShellWithOptions(context.Background(), ws, "", "cat "+secretFile, opts, nil)
	if denyErr == nil || strings.Contains(denyOut, "topsecret") || denyInfo == nil || !denyInfo.SandboxDenied {
		t.Fatalf("expected HomeDir read denial: out=%q info=%+v err=%v", denyOut, denyInfo, denyErr)
	}
}
