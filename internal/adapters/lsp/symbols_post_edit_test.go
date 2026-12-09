package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBatch2FakeLSPHelper(t *testing.T) {
	if os.Getenv("COBO_BATCH2_FAKE_LSP") != "1" {
		return
	}
	reader := bufio.NewReader(os.Stdin)
	writeMsg := func(v any) {
		body, _ := json.Marshal(v)
		fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n", len(body))
		_, _ = os.Stdout.Write(body)
	}
	publishForText := func(uri string, version int, text string) {
		if strings.Contains(text, "SILENT_TIMEOUT") {
			return
		}
		var diags []map[string]any
		for idx, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "ERR_OLD") {
				diags = append(diags, map[string]any{
					"range":    map[string]any{"start": map[string]int{"line": idx, "character": 1}, "end": map[string]int{"line": idx, "character": 8}},
					"severity": 1,
					"source":   "fakego",
					"message":  "existing failure",
				})
			}
			if strings.Contains(line, "ERR_NEW") {
				diags = append(diags, map[string]any{
					"range":    map[string]any{"start": map[string]int{"line": idx, "character": 2}, "end": map[string]int{"line": idx, "character": 9}},
					"severity": 1,
					"source":   "fakego",
					"message":  "undefined symbol boom",
				})
			}
			if strings.Contains(line, "WARN_ONLY") {
				diags = append(diags, map[string]any{
					"range":    map[string]any{"start": map[string]int{"line": idx, "character": 0}, "end": map[string]int{"line": idx, "character": 4}},
					"severity": 2,
					"source":   "fakego",
					"message":  "unused style hint",
				})
			}
		}
		writeMsg(map[string]any{
			"jsonrpc": "2.0",
			"method":  "textDocument/publishDiagnostics",
			"params": map[string]any{
				"uri":         uri,
				"version":     version,
				"diagnostics": diags,
			},
		})
	}
	for {
		body, err := readLSPMessage(reader)
		if err != nil {
			if err == io.EOF {
				os.Exit(0)
			}
			os.Exit(1)
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(body, &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"capabilities": map[string]any{
						"textDocumentSync":        1,
						"hoverProvider":           true,
						"documentSymbolProvider":  true,
						"workspaceSymbolProvider": true,
					},
				},
			})
		case "textDocument/didOpen":
			var p struct {
				TextDocument struct {
					URI     string `json:"uri"`
					Version int    `json:"version"`
					Text    string `json:"text"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(req.Params, &p)
			publishForText(p.TextDocument.URI, p.TextDocument.Version, p.TextDocument.Text)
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
			text := ""
			if len(p.ContentChanges) > 0 {
				text = p.ContentChanges[0].Text
			}
			publishForText(p.TextDocument.URI, p.TextDocument.Version, text)
		case "textDocument/hover":
			var p struct {
				Position lspPosition `json:"position"`
			}
			_ = json.Unmarshal(req.Params, &p)
			switch p.Position.Line {
			case 0:
				writeMsg(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
					"contents": map[string]any{"kind": "markdown", "value": "```go\nfunc Serve(addr string) error\n```\nStarts listener."},
				}})
			case 1:
				writeMsg(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
					"contents": []any{map[string]any{"language": "go", "value": "var Port int"}, "Listening TCP port."},
				}})
			default:
				writeMsg(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": nil})
			}
		case "textDocument/documentSymbol":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if strings.HasSuffix(p.TextDocument.URI, "flat.go") {
				writeMsg(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": []map[string]any{
					{
						"name":          "Run",
						"kind":          6,
						"containerName": "App",
						"location":      map[string]any{"uri": p.TextDocument.URI, "range": map[string]any{"start": map[string]int{"line": 2, "character": 5}, "end": map[string]int{"line": 2, "character": 8}}},
					},
				}})
			} else {
				writeMsg(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": []map[string]any{
					{
						"name":           "Server",
						"detail":         "struct",
						"kind":           23,
						"range":          map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 5, "character": 1}},
						"selectionRange": map[string]any{"start": map[string]int{"line": 0, "character": 5}, "end": map[string]int{"line": 0, "character": 11}},
						"children": []map[string]any{
							{
								"name":           "Serve",
								"detail":         "(addr string) error",
								"kind":           6,
								"range":          map[string]any{"start": map[string]int{"line": 2, "character": 0}, "end": map[string]int{"line": 4, "character": 1}},
								"selectionRange": map[string]any{"start": map[string]int{"line": 2, "character": 14}, "end": map[string]int{"line": 2, "character": 19}},
							},
						},
					},
				}})
			}
		case "workspace/symbol":
			var p struct {
				Query string `json:"query"`
			}
			_ = json.Unmarshal(req.Params, &p)
			ws := os.Getenv("COBO_BATCH2_FAKE_WS")
			uri := pathToURI(filepath.Join(ws, "main.go"))
			var items []map[string]any
			if strings.Contains(strings.ToLower("Serve"), strings.ToLower(p.Query)) {
				items = append(items, map[string]any{
					"name":          "Serve",
					"kind":          6,
					"containerName": "Server",
					"location":      map[string]any{"uri": uri, "range": map[string]any{"start": map[string]int{"line": 2, "character": 14}, "end": map[string]int{"line": 2, "character": 19}}},
				})
			}
			writeMsg(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": items})
		case "shutdown":
			writeMsg(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": nil})
		case "exit":
			os.Exit(0)
		}
	}
}

func newFakeLSPManager(t *testing.T, ws string) *Manager {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "COBO_BATCH2_FAKE_LSP=1", "COBO_BATCH2_FAKE_WS="+ws)
	mgr := NewManager(ws, env, map[string]ServerConfig{
		"go": {Command: exe, Args: []string{"-test.run=^TestBatch2FakeLSPHelper$"}},
	})
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func TestHoverDocumentAndWorkspaceSymbols(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/test\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("type Server struct{}\nvar Port int\nfunc (Server) Serve(addr string) error { return nil }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "flat.go"), []byte("package main\n\nfunc Run() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := newFakeLSPManager(t, ws)
	ctx := context.Background()

	// Auto-detect via go.mod when no server is running and pathHint is empty.
	wsOut, err := mgr.WorkspaceSymbol(ctx, "Serv", "")
	if err != nil {
		t.Fatalf("WorkspaceSymbol auto-detect failed: %v", err)
	}
	if !strings.Contains(wsOut, "main.go:3:15 [method] Server.Serve") {
		t.Fatalf("unexpected workspaceSymbol output: %s", wsOut)
	}

	// Hover MarkupContent, MarkedString slice, and null.
	h1, err := mgr.Hover(ctx, "main.go", 1, 6)
	if err != nil || !strings.Contains(h1, "func Serve(addr string) error") || !strings.Contains(h1, "Starts listener.") {
		t.Fatalf("unexpected hover 1: %q err=%v", h1, err)
	}
	h2, err := mgr.Hover(ctx, "main.go", 2, 5)
	if err != nil || !strings.Contains(h2, "```go\nvar Port int\n```") || !strings.Contains(h2, "Listening TCP port.") {
		t.Fatalf("unexpected hover 2: %q err=%v", h2, err)
	}
	h3, err := mgr.Hover(ctx, "main.go", 3, 1)
	if err != nil || !strings.Contains(h3, "No hover information") {
		t.Fatalf("unexpected hover 3: %q err=%v", h3, err)
	}

	// Hierarchical DocumentSymbol tree.
	tree, err := mgr.DocumentSymbol(ctx, "main.go")
	if err != nil {
		t.Fatalf("DocumentSymbol hierarchical failed: %v", err)
	}
	if !strings.Contains(tree, "[struct] Server — struct (main.go:1:6, L1-L6)") ||
		!strings.Contains(tree, "  [method] Serve — (addr string) error (main.go:3:15, L3-L5)") {
		t.Fatalf("unexpected hierarchical documentSymbol output:\n%s", tree)
	}

	// Flat SymbolInformation fallback.
	flat, err := mgr.DocumentSymbol(ctx, "flat.go")
	if err != nil || !strings.Contains(flat, "[method] App.Run (flat.go:3:6)") {
		t.Fatalf("unexpected flat documentSymbol output: %q err=%v", flat, err)
	}
}

func TestPostEditDiagnosticsPrioritizesNewClearsCleanAndSkipsStale(t *testing.T) {
	ws := t.TempDir()
	mainPath := filepath.Join(ws, "main.go")
	if err := os.WriteFile(mainPath, []byte("package main\n// WARN_ONLY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := newFakeLSPManager(t, ws)
	ctx := context.Background()

	// Warning-only file emits empty post-edit output (no noise).
	if got := mgr.PostEditDiagnostics(ctx, []string{"main.go"}); got != "" {
		t.Fatalf("expected empty output for warning-only file, got:\n%s", got)
	}

	// Introducing ERR_OLD surfaces error tagged [error/new] against the clean baseline.
	if err := os.WriteFile(mainPath, []byte("package main\n// ERR_OLD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got1 := mgr.PostEditDiagnostics(ctx, []string{"main.go"})
	if !strings.Contains(got1, "main.go:2:2 [error/new] (fakego) existing failure") {
		t.Fatalf("expected baseline-diffed error, got:\n%s", got1)
	}

	// Keeping ERR_OLD on line 2 and adding ERR_NEW on line 3 lists [error/new] FIRST.
	if err := os.WriteFile(mainPath, []byte("package main\n// ERR_OLD\n// ERR_NEW\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got2 := mgr.PostEditDiagnostics(ctx, []string{"main.go"})
	newIdx := strings.Index(got2, "main.go:3:3 [error/new] (fakego) undefined symbol boom")
	oldIdx := strings.Index(got2, "main.go:2:2 [error] (fakego) existing failure")
	if newIdx < 0 || oldIdx < 0 || newIdx >= oldIdx {
		t.Fatalf("expected new error sorted ahead of pre-existing error, got:\n%s", got2)
	}

	// Timeout without fresh published version must NOT replay stale errors.
	if err := os.WriteFile(mainPath, []byte("package main\n// SILENT_TIMEOUT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if stale := mgr.PostEditDiagnostics(ctx, []string{"main.go"}); stale != "" {
		t.Fatalf("expected stale diagnostics to be suppressed on timeout, got:\n%s", stale)
	}

	// Resolving all errors emits a one-line recovery confirmation, then silence on the next clean edit.
	if err := os.WriteFile(mainPath, []byte("package main\nfunc ok() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gotClean := mgr.PostEditDiagnostics(ctx, []string{"main.go"})
	if !strings.Contains(gotClean, "main.go: clean (previous errors resolved)") {
		t.Fatalf("expected resolved confirmation, got:\n%s", gotClean)
	}
	if err := os.WriteFile(mainPath, []byte("package main\nfunc ok2() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if quiet := mgr.PostEditDiagnostics(ctx, []string{"main.go"}); quiet != "" {
		t.Fatalf("expected silence on subsequent clean edit, got:\n%s", quiet)
	}

	// Missing binary is cached cleanly and returns empty string without error.
	missingMgr := NewManager(ws, os.Environ(), map[string]ServerConfig{
		"go": {Command: "cobo-definitely-missing-lsp-binary-xyz"},
	})
	defer func() { _ = missingMgr.Close() }()
	if got := missingMgr.PostEditDiagnostics(ctx, []string{"main.go"}); got != "" {
		t.Fatalf("expected empty output for missing binary, got %q", got)
	}
	missingMgr.mu.Lock()
	cached := len(missingMgr.unavailable) == 1
	missingMgr.mu.Unlock()
	if !cached {
		t.Fatal("expected missing LSP binary to be cached in unavailable map")
	}
}
