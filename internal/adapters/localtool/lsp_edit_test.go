package localtool

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
)

func TestLocaltoolFakeLSPHelper(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "lt-fake-lsp" {
		return
	}
	r := bufio.NewReader(os.Stdin)
	writeMsg := func(v any) {
		body, _ := json.Marshal(v)
		fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n", len(body))
		_, _ = os.Stdout.Write(body)
	}
	for {
		contentLen := 0
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				if err == io.EOF {
					os.Exit(0)
				}
				os.Exit(1)
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if v, ok := strings.CutPrefix(strings.ToLower(line), "content-length:"); ok {
				contentLen, _ = strconv.Atoi(strings.TrimSpace(v))
			}
		}
		buf := make([]byte, contentLen)
		if _, err := io.ReadFull(r, buf); err != nil {
			os.Exit(1)
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(buf, &req)
		publish := func(uri string, version int, text string) {
			var diags []map[string]any
			if strings.Contains(text, "BROKEN_TOKEN") {
				diags = append(diags, map[string]any{
					"range":    map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 6}},
					"severity": 1,
					"source":   "fakego",
					"message":  "syntax error near BROKEN_TOKEN",
				})
			}
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"method":  "textDocument/publishDiagnostics",
				"params":  map[string]any{"uri": uri, "version": version, "diagnostics": diags},
			})
		}
		switch req.Method {
		case "initialize":
			writeMsg(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"capabilities": map[string]any{"textDocumentSync": 1}}})
		case "textDocument/didOpen":
			var p struct {
				TextDocument struct {
					URI     string `json:"uri"`
					Version int    `json:"version"`
					Text    string `json:"text"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(req.Params, &p)
			publish(p.TextDocument.URI, p.TextDocument.Version, p.TextDocument.Text)
		case "textDocument/didChange":
			var p struct {
				TextDocument struct {
					URI     string `json:"uri"`
					Version int    `json:"version"`
				} `json:"textDocument"`
				ContentChanges []struct {
					Text string `json:"text"`
				} `json:"contentChanges"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if len(p.ContentChanges) > 0 {
				publish(p.TextDocument.URI, p.TextDocument.Version, p.ContentChanges[0].Text)
			}
		case "shutdown":
			writeMsg(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": nil})
		case "exit":
			os.Exit(0)
		}
	}
}

func TestPostEditAutoDiagnosticsAndLSPValidation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\nvar x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "b.go"), []byte("package a\nvar y = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	buildEnv := func(autoDiag *bool) app.Environment {
		t.Helper()
		env, err := (Factory{HomeDir: t.TempDir()}).Build(context.Background(), ws, app.BuildOptions{
			ExtraReadDirs: []string{filepath.Dir(exe)},
			LSP: &config.LSPConfig{
				AutoDiagnostics: autoDiag,
				Servers: map[string]config.LSPServerConfig{
					"go": {Command: exe, Args: []string{"-test.run=^TestLocaltoolFakeLSPHelper$", "--", "lt-fake-lsp"}},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(env.Cleanup)
		return env
	}

	// Default autoDiagnostics (nil -> true) reports errors after edit_file and apply_patch.
	env := buildEnv(nil)
	editTool, _ := env.Tools.Lookup("edit_file")
	res, err := editTool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"path":"a.go","old":"var x = 1","new":"var x = BROKEN_TOKEN"}`),
	})
	if err != nil {
		t.Fatalf("edit_file failed: %v", err)
	}
	if !strings.Contains(res.Text, "[LSP diagnostics]") || !strings.Contains(res.Text, "syntax error near BROKEN_TOKEN") {
		t.Fatalf("expected post-edit LSP diagnostic after edit_file, got:\n%s", res.Text)
	}

	patchTool, _ := env.Tools.Lookup("apply_patch")
	patchRes, err := patchTool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"patch":"*** Begin Patch\n*** Update File: b.go\n@@\n-var y = 1\n+var y = BROKEN_TOKEN\n*** End Patch"}`),
	})
	if err != nil {
		t.Fatalf("apply_patch failed: %v", err)
	}
	if !strings.Contains(patchRes.Text, "b.go:1:1") || !strings.Contains(patchRes.Text, "syntax error near BROKEN_TOKEN") {
		t.Fatalf("expected post-edit LSP diagnostic after apply_patch, got:\n%s", patchRes.Text)
	}

	// Pre-approval ValidateArgs checks required parameters per LSP action.
	lspTool, _ := env.Tools.Lookup("lsp")
	val := lspTool.(agent.ArgumentValidator)
	if err := val.ValidateArgs(json.RawMessage(`{"action":"hover","path":"a.go"}`)); err == nil {
		t.Fatal("hover without line/col must fail validation")
	}
	if err := val.ValidateArgs(json.RawMessage(`{"action":"documentSymbol"}`)); err == nil {
		t.Fatal("documentSymbol without path must fail validation")
	}
	if err := val.ValidateArgs(json.RawMessage(`{"action":"workspaceSymbol","query":"Server"}`)); err != nil {
		t.Fatalf("workspaceSymbol without path should pass validation, got: %v", err)
	}

	// Explicit autoDiagnostics=false disables post-edit diagnostic output.
	off := false
	envOff := buildEnv(&off)
	editOff, _ := envOff.Tools.Lookup("edit_file")
	resOff, err := editOff.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"path":"a.go","old":"var x = BROKEN_TOKEN","new":"var z = BROKEN_TOKEN"}`),
	})
	if err != nil {
		t.Fatalf("edit_file (autoDiagnostics=false) failed: %v", err)
	}
	if strings.Contains(resOff.Text, "[LSP diagnostics]") {
		t.Fatalf("did not expect LSP diagnostics when autoDiagnostics=false, got:\n%s", resOff.Text)
	}
}
