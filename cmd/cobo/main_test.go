package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xcfyl/cobo/internal/adapters/localtool"
	"github.com/xcfyl/cobo/internal/adapters/provider"
	"github.com/xcfyl/cobo/internal/adapters/sqlite"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/cobotui"
	"github.com/xcfyl/cobo/internal/httpapi"
)

type memCreds struct{}

func (memCreds) Get(string) (string, error) { return "", nil }
func (memCreds) Set(string, string) error   { return nil }

func startTestDaemon(t *testing.T, modelURL string) (daemonURL, token string, svc *app.Service, stop func()) {
	t.Helper()
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	svc = app.New(store, provider.New(), memCreds{}, localtool.Factory{})
	p, err := svc.SaveProfile(app.Profile{
		Name: "ci-model", Protocol: "chat-completions", URL: modelURL, Model: "ci-1",
	}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Default(p.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); svc.Worker(ctx) }()
	token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	srv := httptest.NewServer(httpapi.New(svc, token))
	return srv.URL, token, svc, func() {
		srv.Close()
		cancel()
		<-done
		_ = store.Close()
	}
}

func TestHeadlessCLIExecRunApprovalAndDeterministicExitCodes(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\nfunc main() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var editTurn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")

		switch {
		case strings.Contains(body, "FAIL_NOW"):
			http.Error(w, `{"error":{"message":"provider hard error"}}`, http.StatusBadRequest)
		case strings.Contains(body, "NEED_APPROVAL"):
			if !strings.Contains(body, "Updated note.txt") && editTurn.Add(1)%2 == 1 {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"e1\",\"type\":\"function\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"note.txt\\\",\\\"new\\\":\\\"ok\\\\n\\\",\\\"create\\\":true}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"edit approved and completed\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case strings.Contains(body, "FOLLOWUP_CHECK"):
			if !strings.Contains(body, "review passed: 0 issues") {
				t.Errorf("cobo run did not preserve prior session history: %s", body)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"followup verified\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			if !strings.Contains(body, "func main()") {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"r1\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"main.go\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"review passed: 0 issues\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":15}}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	daemonURL, token, svc, stop := startTestDaemon(t, cloud.URL)
	defer stop()

	// 1. Non-TTY `cobo exec --mode read-only --json` completes with exit code 0 and valid JSONL.
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{
		"exec", "--url", daemonURL, "--token", token,
		"--workspace", ws, "--mode", "read-only", "--json",
		"inspect main.go",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitCompleted {
		t.Fatalf("exec exit code = %d, want 0; stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected JSONL events + final summary, got %d lines:\n%s", len(lines), stdout.String())
	}
	var sawToolFinished bool
	var final execResult
	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("line %d is not valid JSON: %v\n%s", i, err, line)
		}
		if obj["type"] == "tool.finished" {
			sawToolFinished = true
		}
		if i == len(lines)-1 {
			if err := json.Unmarshal([]byte(line), &final); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !sawToolFinished || final.Type != "exec.result" || final.State != "completed" || final.ExitCode != 0 || final.Text != "review passed: 0 issues" || final.SessionID == "" {
		t.Fatalf("unexpected exec JSONL result: sawTool=%v final=%+v", sawToolFinished, final)
	}

	// 2. `cobo run --session <id> --json` continues the same session.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"run", "--url", daemonURL, "--token", token,
		"--session", final.SessionID, "--json",
		"FOLLOWUP_CHECK",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitCompleted || !strings.Contains(stdout.String(), "followup verified") {
		t.Fatalf("run exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// 3. Approval required: without --auto-approve -> exit code 3 (ExitApproval).
	if err := svc.SaveToolPolicy(app.ToolPolicy{RequireApproval: []string{"edit_file"}}); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"exec", "--url", daemonURL, "--token", token,
		"--workspace", ws, "--json", "NEED_APPROVAL",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitApproval {
		t.Fatalf("expected ExitApproval (3), got %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// 4. With --auto-approve -> completes with exit code 0!
	editTurn.Store(0)
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"exec", "--url", daemonURL, "--token", token,
		"--workspace", ws, "--json", "--auto-approve", "NEED_APPROVAL",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitCompleted {
		t.Fatalf("expected ExitCompleted with --auto-approve, got %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// 5. Provider failure -> deterministic exit code 1 (ExitFailed).
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"exec", "--url", daemonURL, "--token", token,
		"--workspace", ws, "--json", "FAIL_NOW",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitFailed {
		t.Fatalf("expected ExitFailed (1), got %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}

func TestDefaultAndTUISubcommandRouting(t *testing.T) {
	orig := tuiRunner
	defer func() { tuiRunner = orig }()

	var got cobotui.Options
	var calls int
	tuiRunner = func(opts cobotui.Options) error {
		calls++
		got = opts
		return nil
	}

	var stdout, stderr bytes.Buffer
	if code := runCLI(context.Background(), nil, strings.NewReader(""), &stdout, &stderr); code != ExitCompleted || calls != 1 {
		t.Fatalf("default launch code=%d calls=%d stderr=%s", code, calls, stderr.String())
	}
	if got.Transparent != nil {
		t.Fatalf("expected nil Transparent override when flag omitted, got %v", *got.Transparent)
	}

	if code := runCLI(context.Background(), []string{
		"tui", "--session", "sess_42", "-C", "/tmp/ws", "--theme", "paper-draft", "--transparent",
	}, strings.NewReader(""), &stdout, &stderr); code != ExitCompleted || calls != 2 {
		t.Fatalf("tui subcommand code=%d calls=%d stderr=%s", code, calls, stderr.String())
	}
	if got.SessionID != "sess_42" || got.Workspace != "/tmp/ws" || got.ThemeID != "paper-draft" || got.Transparent == nil || !*got.Transparent {
		t.Fatalf("unexpected TUI options: %+v", got)
	}

	// Top-level flag shorthand routes directly to TUI.
	if code := runCLI(context.Background(), []string{"--theme", "moss-lab"}, strings.NewReader(""), &stdout, &stderr); code != ExitCompleted || calls != 3 || got.ThemeID != "moss-lab" {
		t.Fatalf("top-level flag shorthand code=%d calls=%d opts=%+v", code, calls, got)
	}

	// -h still prints usage and exits with ExitUsage.
	stderr.Reset()
	if code := runCLI(context.Background(), []string{"--help"}, strings.NewReader(""), &stdout, &stderr); code != ExitUsage || !strings.Contains(stderr.String(), "cobo [tui]") {
		t.Fatalf("help code=%d stderr=%s", code, stderr.String())
	}
}

func TestHeadlessCLIM65FlagsAndAskUser(t *testing.T) {
	ws := t.TempDir()
	schemaFile := filepath.Join(ws, "schema.json")
	if err := os.WriteFile(schemaFile, []byte(`{"type":"object","properties":{"ok":{"type":"boolean"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var askTurn atomic.Int32
	var sawNonInteractiveNote atomic.Bool
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.Contains(body, "CONTINUE_LAST"):
			if !strings.Contains(body, "assumed A") {
				t.Errorf("--session last did not pick previous workspace session: %s", body)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"continued ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case strings.Contains(body, "ASK_NOW"):
			if askTurn.Add(1) == 1 {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"q1\",\"type\":\"function\",\"function\":{\"name\":\"ask_user\",\"arguments\":\"{\\\"questions\\\":[{\\\"question\\\":\\\"Pick one\\\",\\\"options\\\":[\\\"A\\\",\\\"B\\\"]}]}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
				return
			}
			if strings.Contains(body, "non-interactive mode") {
				sawNonInteractiveNote.Store(true)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"assumed A\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case strings.Contains(body, "BAD_JSON"):
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"not json at all\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case strings.Contains(body, "GOOD_JSON"):
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"ok\\\":true}\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	daemonURL, token, _, stop := startTestDaemon(t, cloud.URL)
	defer stop()

	// 1. --output-schema passes on valid JSON and fails on non-JSON.
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{
		"exec", "--url", daemonURL, "--token", token, "-C", ws, "--output-schema", schemaFile, "GOOD_JSON",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitCompleted || strings.TrimSpace(stdout.String()) != `{"ok":true}` {
		t.Fatalf("valid schema code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"exec", "--url", daemonURL, "--token", token, "-C", ws, "--output-schema", schemaFile, "BAD_JSON",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitFailed || !strings.Contains(stderr.String(), "not valid JSON") {
		t.Fatalf("invalid schema expected ExitFailed, got code=%d stderr=%q", code, stderr.String())
	}

	// 2. ask_user under --auto-approve sends non-interactive denial note instead of blind approve.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"exec", "--url", daemonURL, "--token", token, "-C", ws, "--auto-approve", "ASK_NOW",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitCompleted || !sawNonInteractiveNote.Load() {
		t.Fatalf("ask_user auto-approve code=%d sawNote=%v stdout=%q stderr=%q", code, sawNonInteractiveNote.Load(), stdout.String(), stderr.String())
	}

	// 3. cobo run --session last attaches to the latest session for this workspace.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"run", "--url", daemonURL, "--token", token, "-C", ws, "--session", "last", "CONTINUE_LAST",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitCompleted || !strings.Contains(stdout.String(), "continued ok") {
		t.Fatalf("--session last code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}
