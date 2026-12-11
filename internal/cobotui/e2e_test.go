package cobotui_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/localtool"
	"github.com/xcfyl/cobo/internal/adapters/provider"
	"github.com/xcfyl/cobo/internal/adapters/sqlite"
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/cobotui"
	"github.com/xcfyl/cobo/internal/httpapi"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

type noopCreds struct{}

func (noopCreds) Get(string) (string, error) { return "", nil }
func (noopCreds) Set(string, string) error   { return nil }

// TestEndToEndAgainstRealCobod verifies cobotui.Client, SSE streaming, 4-tier approval,
// policy/model/mode REST contracts, and Root transcript rendering against the real
// sqlite + app.Service + httpapi.New server stack.
func TestEndToEndAgainstRealCobod(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "calc.go"), []byte("package calc\nfunc Add(a, b int) int { return a - b }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c_read\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"calc.go\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
			return
		case 2:
			if !strings.Contains(body, "Updated calc.go") {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c_edit\",\"type\":\"function\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"calc.go\\\",\\\"old\\\":\\\"return a - b\\\",\\\"new\\\":\\\"return a + b\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
				return
			}
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"已修复 `calc.go` 加法实现。\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":320,\"completion_tokens\":24}}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	home := t.TempDir()
	svc := app.New(store, provider.New(), noopCreds{}, localtool.Factory{})
	svc.SetHomeDir(home)
	prof, err := svc.SaveProfile(app.Profile{
		Name:     "e2e-model",
		Protocol: "chat-completions",
		URL:      cloud.URL,
		Model:    "e2e-1",
		Context:  65536,
		Output:   4096,
	}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Default(prof.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PatchConfig("global", "", "", map[string]any{
		"policy.requireApproval": []string{"edit_file"},
	}); err != nil {
		t.Fatal(err)
	}

	wctx, wcancel := context.WithCancel(context.Background())
	wdone := make(chan struct{})
	go func() { defer close(wdone); svc.Worker(wctx) }()
	defer func() {
		wcancel()
		<-wdone
	}()

	const token = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	apiSrv := httptest.NewServer(httpapi.New(svc, token))
	defer apiSrv.Close()

	// Write a real endpoint.json in COBO_HOME to exercise endpoint resolution too.
	epJSON := fmt.Sprintf(`{"url":%q,"token":%q}`, apiSrv.URL, token)
	if err := os.WriteFile(filepath.Join(home, "endpoint.json"), []byte(epJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cli := cobotui.NewClient(home, "", "")
	if err := cli.Health(ctx); err != nil {
		t.Fatalf("Health via endpoint.json failed: %v", err)
	}
	sess, err := cli.CreateSession(ctx, ws, "e2e-calc", prof.ID, "workspace-write", false)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	files, err := cli.SessionFiles(ctx, sess.ID, "", 50)
	if err != nil || len(files) != 1 || files[0] != "calc.go" {
		t.Fatalf("SessionFiles got %v err=%v", files, err)
	}
	if err := cli.SelectPermission(ctx, sess.ID, "workspace-write"); err != nil {
		t.Fatalf("SelectPermission: %v", err)
	}
	if err := cli.SelectModel(ctx, sess.ID, prof.ID); err != nil {
		t.Fatalf("SelectModel: %v", err)
	}

	snap, err := cli.Snapshot(ctx, sess.ID)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	state := cobotui.NewSessionState(snap)

	if _, err := cli.Submit(ctx, sess.ID, agent.ID(), "修复 calc.go", nil); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()

	var approvedOnce bool
	errCh := make(chan error, 1)
	go func() {
		errCh <- cli.StreamSessionEvents(streamCtx, sess.ID, state.Snap.After,
			func(ev app.Event) {
				state.ApplyEvent(ev)
				if appr := state.PendingApproval(); appr != nil && !approvedOnce {
					approvedOnce = true
					if _, aerr := cli.AnswerApproval(ctx, appr.ID, app.ApprovalAnswer{
						Approve: true,
						Scope:   "allow_once",
					}); aerr != nil {
						t.Errorf("AnswerApproval: %v", aerr)
					}
				}
				if ev.Type == "run.completed" || ev.Type == "run.failed" {
					stopStream()
				}
			},
			func(p app.Partial) {
				state.ApplyPartial(p)
			},
		)
	}()

	select {
	case <-errCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for real cobod SSE run completion")
	}

	if !approvedOnce {
		t.Fatal("expected edit_file to trigger real approval round-trip")
	}
	if len(state.Snap.Runs) != 1 || state.Snap.Runs[0].State != "completed" {
		t.Fatalf("expected completed run, got %+v", state.Snap.Runs)
	}
	updated, err := os.ReadFile(filepath.Join(ws, "calc.go"))
	if err != nil || !strings.Contains(string(updated), "return a + b") {
		t.Fatalf("calc.go not updated: %q err=%v", string(updated), err)
	}
	if len(state.Snap.Tools) == 0 {
		t.Fatal("expected at least 1 recorded tool call")
	}
	if _, err := cli.ToolLog(ctx, sess.ID, state.Snap.Tools[0].ID); err != nil {
		t.Fatalf("ToolLog(%s): %v", state.Snap.Tools[0].ID, err)
	}
	cfgRes, err := cli.Config(ctx, ws, sess.ID)
	if err != nil || cfgRes.Effective.Policy == nil || !slices.Contains(cfgRes.Effective.Policy.RequireApproval, "edit_file") {
		t.Fatalf("Config policy mismatch: %+v err=%v", cfgRes.Effective.Policy, err)
	}

	// Render final hydrated snapshot through cobotui.Root in testkit.
	root := cobotui.NewRoot(cli, cobotui.Options{HomeDir: home})
	defer root.Close()
	root.SetSnapshot(state.Snap)
	h := testkit.New(120, 28, root, theme.Default(false), cobotui.BuildKeymap())
	plain := h.PlainText()
	if !strings.Contains(plain, "calc.go") || !strings.Contains(plain, "已修复") || !strings.Contains(plain, "+1 -1") {
		t.Fatalf("rendered live transcript missing expected content:\n%s", plain)
	}
}
