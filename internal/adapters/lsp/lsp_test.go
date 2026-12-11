package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
)

type mockLogEntry struct {
	Event       string          `json:"event"`
	Method      string          `json:"method,omitempty"`
	URI         string          `json:"uri,omitempty"`
	LanguageID  string          `json:"languageId,omitempty"`
	Version     int             `json:"version,omitempty"`
	Line        int             `json:"line,omitempty"`
	Character   int             `json:"character,omitempty"`
	IncludeDecl *bool           `json:"includeDecl,omitempty"`
	ID          json.RawMessage `json:"id,omitempty"`
	HasResult   bool            `json:"hasResult,omitempty"`
	ResultRaw   string          `json:"resultRaw,omitempty"`
	RootURI     string          `json:"rootUri,omitempty"`
	LinkSupport bool            `json:"linkSupport,omitempty"`
	PID         int             `json:"pid,omitempty"`
}

func appendMockLog(logPath string, entry mockLogEntry) {
	if logPath == "" {
		return
	}
	entry.PID = os.Getpid()
	b, err := json.Marshal(entry)
	if err != nil {
		return
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
}

func writeMockFrame(w *bufio.Writer, msg any, extraHeaderFirst bool) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if extraHeaderFirst {
		if _, err := fmt.Fprintf(w, "Content-Type: application/vscode-jsonrpc; charset=utf-8\r\nContent-Length: %d\r\n\r\n", len(body)); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(w, "Content-Length: %d\r\nContent-Type: application/vscode-jsonrpc; charset=utf-8\r\n\r\n", len(body)); err != nil {
			return err
		}
	}
	if _, err := w.Write(body); err != nil {
		return err
	}
	return w.Flush()
}

// TestMockLSPHelper acts as a self-contained stdio LSP server when COBO_TEST_MOCK_LSP=1.
func TestMockLSPHelper(t *testing.T) {
	if os.Getenv("COBO_TEST_MOCK_LSP") != "1" {
		return
	}

	logPath := os.Getenv("COBO_TEST_MOCK_LOG")
	mode := os.Getenv("COBO_TEST_MOCK_MODE")
	sendServerReqs := os.Getenv("COBO_TEST_MOCK_SERVER_REQ") == "1"
	crashMarker := os.Getenv("COBO_TEST_MOCK_CRASH_MARKER")

	// Emit stderr noise to ensure client drains stderr cleanly.
	_, _ = fmt.Fprintln(os.Stderr, "mock-lsp: starting up on stdio")

	reader := bufio.NewReader(os.Stdin)
	writer := bufio.NewWriter(os.Stdout)
	docs := make(map[string]string)
	extraFirst := true

	send := func(msg any) {
		extraFirst = !extraFirst
		_ = writeMockFrame(writer, msg, extraFirst)
	}

	publishDiags := func(uri string, version int, text string) {
		if strings.Contains(text, "SILENT_NO_DIAG") {
			return
		}
		if strings.Contains(text, "STALE_FIRST") && version > 1 {
			staleVer := version - 1
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "textDocument/publishDiagnostics",
				"params": map[string]any{
					"uri":     uri,
					"version": staleVer,
					"diagnostics": []map[string]any{
						{
							"range": map[string]any{
								"start": map[string]any{"line": 0, "character": 0},
								"end":   map[string]any{"line": 0, "character": 5},
							},
							"severity": 1,
							"source":   "mockls",
							"message":  "stale error from previous version",
						},
					},
				},
			})
			time.Sleep(25 * time.Millisecond)
		}

		var diags []map[string]any
		switch {
		case mode == "many-diags":
			for i := range 55 {
				diags = append(diags, map[string]any{
					"range": map[string]any{
						"start": map[string]any{"line": i, "character": 0},
						"end":   map[string]any{"line": i, "character": 1},
					},
					"severity": 2,
					"source":   "linter",
					"message":  fmt.Sprintf("issue #%d", i+1),
				})
			}
		case strings.Contains(text, "ERROR_TOKEN"):
			diags = []map[string]any{
				{
					"range": map[string]any{
						"start": map[string]any{"line": 1, "character": 4},
						"end":   map[string]any{"line": 1, "character": 15},
					},
					"severity": 1,
					"source":   "mockls",
					"message":  "undefined identifier\nERROR_TOKEN",
				},
				{
					"range": map[string]any{
						"start": map[string]any{"line": 0, "character": 0},
						"end":   map[string]any{"line": 0, "character": 7},
					},
					"severity": 2,
					"message":  "unused header",
				},
			}
		default:
			diags = []map[string]any{}
		}

		params := map[string]any{
			"uri":         uri,
			"diagnostics": diags,
		}
		if mode != "omit-diag-version" {
			params["version"] = version
		}
		send(map[string]any{
			"jsonrpc": "2.0",
			"method":  "textDocument/publishDiagnostics",
			"params":  params,
		})
	}

	awaitServerReqReplies := func(expected int) {
		got := 0
		for got < expected {
			raw, err := readLSPMessage(reader)
			if err != nil {
				os.Exit(2)
			}
			var resp map[string]json.RawMessage
			if err := json.Unmarshal(raw, &resp); err != nil {
				continue
			}
			if _, hasMethod := resp["method"]; hasMethod {
				continue
			}
			resRaw, hasRes := resp["result"]
			appendMockLog(logPath, mockLogEntry{
				Event:     "client_reply",
				ID:        resp["id"],
				HasResult: hasRes,
				ResultRaw: strings.TrimSpace(string(resRaw)),
			})
			got++
		}
	}

	for {
		body, err := readLSPMessage(reader)
		if err != nil {
			os.Exit(0)
		}
		var env rpcEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			continue
		}

		switch env.Method {
		case "initialize":
			var p struct {
				RootURI      string `json:"rootUri"`
				Capabilities struct {
					TextDocument struct {
						Definition struct {
							LinkSupport bool `json:"linkSupport"`
						} `json:"definition"`
					} `json:"textDocument"`
				} `json:"capabilities"`
			}
			_ = json.Unmarshal(env.Params, &p)
			appendMockLog(logPath, mockLogEntry{
				Event:       "initialize",
				RootURI:     p.RootURI,
				LinkSupport: p.Capabilities.TextDocument.Definition.LinkSupport,
			})

			if sendServerReqs {
				// Send multiple server-to-client requests (numeric and string IDs)
				// and wait for client replies before finishing initialize.
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      99,
					"method":  "workspace/configuration",
					"params":  map[string]any{"items": []any{}},
				})
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      "reg-1",
					"method":  "client/registerCapability",
					"params":  map[string]any{"registrations": []any{}},
				})
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      100,
					"method":  "window/workDoneProgress/create",
					"params":  map[string]any{"token": "tok-1"},
				})
				awaitServerReqReplies(3)
			}

			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": map[string]any{
					"capabilities": map[string]any{
						"textDocumentSync":   1,
						"definitionProvider": true,
						"referencesProvider": true,
					},
				},
			})

		case "initialized":
			appendMockLog(logPath, mockLogEntry{Event: "initialized"})

		case "textDocument/didOpen":
			var p struct {
				TextDocument struct {
					URI        string `json:"uri"`
					LanguageID string `json:"languageId"`
					Version    int    `json:"version"`
					Text       string `json:"text"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(env.Params, &p)
			docs[p.TextDocument.URI] = p.TextDocument.Text
			appendMockLog(logPath, mockLogEntry{
				Event:      "didOpen",
				URI:        p.TextDocument.URI,
				LanguageID: p.TextDocument.LanguageID,
				Version:    p.TextDocument.Version,
			})
			publishDiags(p.TextDocument.URI, p.TextDocument.Version, p.TextDocument.Text)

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
			_ = json.Unmarshal(env.Params, &p)
			var text string
			if len(p.ContentChanges) > 0 {
				text = p.ContentChanges[len(p.ContentChanges)-1].Text
			}
			docs[p.TextDocument.URI] = text
			appendMockLog(logPath, mockLogEntry{
				Event:   "didChange",
				URI:     p.TextDocument.URI,
				Version: p.TextDocument.Version,
			})
			publishDiags(p.TextDocument.URI, p.TextDocument.Version, text)

		case "textDocument/definition":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
				Position lspPosition `json:"position"`
			}
			_ = json.Unmarshal(env.Params, &p)
			appendMockLog(logPath, mockLogEntry{
				Event:     "definition",
				URI:       p.TextDocument.URI,
				Line:      p.Position.Line,
				Character: p.Position.Character,
			})

			if mode == "crash-once" && crashMarker != "" {
				if _, err := os.Stat(crashMarker); os.IsNotExist(err) {
					_ = os.WriteFile(crashMarker, []byte("crashed"), 0o600)
					_, _ = fmt.Fprintln(os.Stderr, "mock-lsp: simulated fatal crash")
					os.Exit(1)
				}
			}

			switch {
			case mode == "null-def":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result":  nil,
				})
			case mode == "location-link" || strings.HasSuffix(p.TextDocument.URI, "/link.go"):
				// Return LocationLink where targetSelectionRange differs from targetRange,
				// including a UTF-16 offset after an emoji if present on target line.
				targetURI := p.TextDocument.URI
				if filePath, ok := uriToPath(p.TextDocument.URI); ok {
					defPath := filepath.Join(filepath.Dir(filePath), "defs.go")
					if _, err := os.Stat(defPath); err == nil {
						targetURI = pathToURI(defPath)
					}
				}
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result": []map[string]any{
						{
							"targetUri": targetURI,
							"targetRange": map[string]any{
								"start": map[string]any{"line": 0, "character": 0},
								"end":   map[string]any{"line": 3, "character": 1},
							},
							"targetSelectionRange": map[string]any{
								"start": map[string]any{"line": 2, "character": 5},
								"end":   map[string]any{"line": 2, "character": 11},
							},
						},
					},
				})
			default:
				// Return single Location echoing back the requested line and character
				// (or pointing to target line 1 with UTF-16 offset 16 for emoji round-trip).
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result": map[string]any{
						"uri": p.TextDocument.URI,
						"range": map[string]any{
							"start": map[string]any{"line": p.Position.Line, "character": p.Position.Character},
							"end":   map[string]any{"line": p.Position.Line, "character": p.Position.Character + 3},
						},
					},
				})
			}

		case "textDocument/references":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
				Position lspPosition `json:"position"`
				Context  struct {
					IncludeDeclaration bool `json:"includeDeclaration"`
				} `json:"context"`
			}
			_ = json.Unmarshal(env.Params, &p)
			inc := p.Context.IncludeDeclaration
			appendMockLog(logPath, mockLogEntry{
				Event:       "references",
				URI:         p.TextDocument.URI,
				Line:        p.Position.Line,
				Character:   p.Position.Character,
				IncludeDecl: &inc,
			})

			if mode == "many-refs" {
				locs := make([]map[string]any, 0, 85)
				for i := range 85 {
					locs = append(locs, map[string]any{
						"uri": p.TextDocument.URI,
						"range": map[string]any{
							"start": map[string]any{"line": 0, "character": i % 5},
							"end":   map[string]any{"line": 0, "character": (i % 5) + 1},
						},
					})
				}
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      env.ID,
					"result":  locs,
				})
				continue
			}

			var locs []map[string]any
			if filePath, ok := uriToPath(p.TextDocument.URI); ok {
				otherPath := filepath.Join(filepath.Dir(filePath), "caller.go")
				if p.Context.IncludeDeclaration {
					locs = append(locs, map[string]any{
						"uri": p.TextDocument.URI,
						"range": map[string]any{
							"start": map[string]any{"line": 2, "character": 5},
							"end":   map[string]any{"line": 2, "character": 10},
						},
					})
				}
				locs = append(locs, map[string]any{
					"uri": p.TextDocument.URI,
					"range": map[string]any{
						"start": map[string]any{"line": 5, "character": 1},
						"end":   map[string]any{"line": 5, "character": 6},
					},
				})
				if _, err := os.Stat(otherPath); err == nil {
					locs = append(locs, map[string]any{
						"uri": pathToURI(otherPath),
						"range": map[string]any{
							"start": map[string]any{"line": 3, "character": 8},
							"end":   map[string]any{"line": 3, "character": 13},
						},
					})
				}
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  locs,
			})

		case "shutdown":
			appendMockLog(logPath, mockLogEntry{Event: "shutdown"})
			if mode == "hang-on-shutdown" {
				time.Sleep(5 * time.Second)
				continue
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  nil,
			})

		case "exit":
			appendMockLog(logPath, mockLogEntry{Event: "exit"})
			os.Exit(0)
		}
	}
}

func mockServerConfig() ServerConfig {
	return ServerConfig{
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestMockLSPHelper$"},
	}
}

func mockEnv(logPath string, extra ...string) []string {
	env := append(os.Environ(),
		"COBO_TEST_MOCK_LSP=1",
		"COBO_TEST_MOCK_LOG="+logPath,
	)
	return append(env, extra...)
}

func readMockLogs(t *testing.T, logPath string) []mockLogEntry {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	var out []mockLogEntry
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e mockLogEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("unmarshal mock log line %q: %v", line, err)
		}
		out = append(out, e)
	}
	return out
}

func countEvent(entries []mockLogEntry, event string) int {
	n := 0
	for _, e := range entries {
		if e.Event == event {
			n++
		}
	}
	return n
}

func TestSandboxedManagerRunsLSPInReadOnlyMode(t *testing.T) {
	if !workspace.SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nvar ERROR_TOKEN = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mgr := NewSandboxedManager(dir, map[string]ServerConfig{"go": {
		Command: "/bin/sh",
		Args: []string{"-c", `if (printf blocked > marker) 2>/dev/null; then exit 8; fi
COBO_TEST_MOCK_LSP=1 exec "$1" -test.run='^TestMockLSPHelper$'`, "lsp", executable},
	}}, workspace.CommandOptions{Sandbox: workspace.ModeReadOnly, ExtraReadDirs: []string{filepath.Dir(executable)}})
	defer func() { _ = mgr.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := mgr.Diagnostics(ctx, "main.go")
	if err != nil || !strings.Contains(got, "undefined identifier ERROR_TOKEN") {
		t.Fatalf("sandboxed diagnostics: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker")); !os.IsNotExist(err) {
		t.Fatalf("read-only LSP modified the workspace: %v", err)
	}
}

func TestDiagnosticsAndDidChangeVersionBump(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "mock.jsonl")
	mainFile := filepath.Join(ws, "main.go")

	if err := os.WriteFile(mainFile, []byte("package main\nvar ERROR_TOKEN = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws, mockEnv(logPath), map[string]ServerConfig{
		"go": mockServerConfig(),
	})
	defer func() { _ = mgr.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Initial open reports two diagnostics sorted by line:col (with multiline message flattened).
	got, err := mgr.Diagnostics(ctx, "main.go")
	if err != nil {
		t.Fatalf("Diagnostics initial: %v", err)
	}
	wantLines := []string{
		"main.go:1:1 [warning] unused header",
		"main.go:2:5 [error] (mockls) undefined identifier ERROR_TOKEN",
	}
	if got != strings.Join(wantLines, "\n") {
		t.Fatalf("unexpected diagnostics:\ngot:\n%s\nwant:\n%s", got, strings.Join(wantLines, "\n"))
	}

	// Second call with unchanged content should not emit didChange and returns cached diagnostics.
	gotAgain, err := mgr.Diagnostics(ctx, "main.go")
	if err != nil {
		t.Fatalf("Diagnostics cached: %v", err)
	}
	if gotAgain != got {
		t.Fatalf("cached diagnostics mismatch: got %q want %q", gotAgain, got)
	}

	// Edit file on disk with STALE_FIRST so mock emits stale v1 error before fresh v2 cleared diagnostics.
	if err := os.WriteFile(mainFile, []byte("package main\n// STALE_FIRST fixed\nvar ok = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleared, err := mgr.Diagnostics(ctx, "main.go")
	if err != nil {
		t.Fatalf("Diagnostics after edit: %v", err)
	}
	if want := "No diagnostics reported for main.go."; cleared != want {
		t.Fatalf("expected cleared diagnostics %q, got %q", want, cleared)
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	logs := readMockLogs(t, logPath)
	if countEvent(logs, "initialize") != 1 {
		t.Fatalf("expected 1 initialize, got %d", countEvent(logs, "initialize"))
	}
	if countEvent(logs, "didOpen") != 1 {
		t.Fatalf("expected 1 didOpen, got %d", countEvent(logs, "didOpen"))
	}
	var changeVersions []int
	for _, e := range logs {
		if e.Event == "didChange" {
			changeVersions = append(changeVersions, e.Version)
		}
		if e.Event == "didOpen" && (e.Version != 1 || e.LanguageID != "go") {
			t.Fatalf("unexpected didOpen: %+v", e)
		}
	}
	if len(changeVersions) != 1 || changeVersions[0] != 2 {
		t.Fatalf("expected single didChange version 2, got %v", changeVersions)
	}
}

func TestDiagnosticsCapAt50(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "mock.jsonl")
	if err := os.WriteFile(filepath.Join(ws, "many.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws, mockEnv(logPath, "COBO_TEST_MOCK_MODE=many-diags"), map[string]ServerConfig{
		".go": mockServerConfig(),
	})
	defer func() { _ = mgr.Close() }()

	got, err := mgr.Diagnostics(context.Background(), "many.go")
	if err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}
	lines := strings.Split(got, "\n")
	if len(lines) != 51 {
		t.Fatalf("expected 50 diagnostic lines + summary line (51), got %d", len(lines))
	}
	if lines[50] != "... and 5 more" {
		t.Fatalf("unexpected truncation line: %q", lines[50])
	}
}

func TestDefinitionLocationLocationLinkAndUTF16(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "mock.jsonl")

	// Line 1: `package main`
	// Line 2: `const s = "😀é"; foo()`
	// Runes on line 2 (1-based):
	//  1:c 2:o 3:n 4:s 5:t 6:' ' 7:s 8:' ' 9:= 10:' ' 11:" 12:😀 13:é 14:" 15:; 16:' ' 17:f
	// UTF-16 code units before 'f' (0-based):
	//  11 ASCII (11) + 😀 surrogate pair (2) + é BMP (1) + `"; ` (3) = 17!
	emojiSrc := "package main\nconst s = \"😀é\"; foo()\n"
	if err := os.WriteFile(filepath.Join(ws, "emoji.go"), []byte(emojiSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	defsSrc := "package main\n\nfunc Helper() {}\n"
	if err := os.WriteFile(filepath.Join(ws, "defs.go"), []byte(defsSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "link.go"), []byte("package main\nfunc use() { Helper() }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws, mockEnv(logPath), map[string]ServerConfig{
		"go": mockServerConfig(),
	})
	defer func() { _ = mgr.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1) Single Location with emoji & non-ASCII UTF-16 round-trip.
	gotLoc, err := mgr.Definition(ctx, "emoji.go", 2, 17)
	if err != nil {
		t.Fatalf("Definition Location: %v", err)
	}
	wantLoc := `emoji.go:2:17: const s = "😀é"; foo()`
	if gotLoc != wantLoc {
		t.Fatalf("Definition Location mismatch:\ngot:  %q\nwant: %q", gotLoc, wantLoc)
	}

	// 2) []LocationLink preferring targetSelectionRange (line 2, char 5 -> 3:6 in defs.go).
	gotLink, err := mgr.Definition(ctx, "link.go", 2, 14)
	if err != nil {
		t.Fatalf("Definition LocationLink: %v", err)
	}
	wantLink := "defs.go:3:6: func Helper() {}"
	if gotLink != wantLink {
		t.Fatalf("Definition LocationLink mismatch:\ngot:  %q\nwant: %q", gotLink, wantLink)
	}

	// Verify exact UTF-16 offset sent to server AND single initialize reuse across both files.
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	logs := readMockLogs(t, logPath)
	if countEvent(logs, "initialize") != 1 {
		t.Fatalf("expected 1 initialize, got %d", countEvent(logs, "initialize"))
	}
	foundLinkCap := false
	var defPositions []lspPosition
	for _, e := range logs {
		if e.Event == "initialize" {
			foundLinkCap = e.LinkSupport
		}
		if e.Event == "definition" {
			defPositions = append(defPositions, lspPosition{Line: e.Line, Character: e.Character})
		}
	}
	if !foundLinkCap {
		t.Fatal("expected initialize capabilities to advertise definition.linkSupport=true")
	}
	if len(defPositions) != 2 {
		t.Fatalf("expected 2 definition calls, got %d", len(defPositions))
	}
	if defPositions[0].Line != 1 || defPositions[0].Character != 17 {
		t.Fatalf("expected UTF-16 position (1, 17) for emoji line, got %+v", defPositions[0])
	}
	if defPositions[1].Line != 1 || defPositions[1].Character != 13 {
		t.Fatalf("expected position (1, 13) for link.go, got %+v", defPositions[1])
	}

	// 3) Null definition response.
	nullLog := filepath.Join(t.TempDir(), "null.jsonl")
	nullMgr := NewManager(ws, mockEnv(nullLog, "COBO_TEST_MOCK_MODE=null-def"), map[string]ServerConfig{
		"go": mockServerConfig(),
	})
	defer func() { _ = nullMgr.Close() }()

	gotNull, err := nullMgr.Definition(ctx, "emoji.go", 1, 1)
	if err != nil {
		t.Fatalf("Definition null: %v", err)
	}
	if want := "No definition found for emoji.go:1:1."; gotNull != want {
		t.Fatalf("expected %q, got %q", want, gotNull)
	}
}

func TestReferencesSnippetsAndCap(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "mock.jsonl")

	libSrc := "package main\n\nfunc Greet() string {\n\treturn \"hi\"\n}\n\tGreet()\n"
	callerSrc := "package main\n\nfunc run() {\n\t_ = Greet()\n}\n"
	if err := os.WriteFile(filepath.Join(ws, "lib.go"), []byte(libSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "caller.go"), []byte(callerSrc), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws, mockEnv(logPath), map[string]ServerConfig{
		"go": mockServerConfig(),
	})
	defer func() { _ = mgr.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	got, err := mgr.References(ctx, "lib.go", 3, 6, true)
	if err != nil {
		t.Fatalf("References includeDecl=true: %v", err)
	}
	want := strings.Join([]string{
		"lib.go:3:6: func Greet() string {",
		"lib.go:6:2: Greet()",
		"caller.go:4:9: _ = Greet()",
	}, "\n")
	if got != want {
		t.Fatalf("References mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}

	gotNoDecl, err := mgr.References(ctx, "lib.go", 3, 6, false)
	if err != nil {
		t.Fatalf("References includeDecl=false: %v", err)
	}
	wantNoDecl := strings.Join([]string{
		"lib.go:6:2: Greet()",
		"caller.go:4:9: _ = Greet()",
	}, "\n")
	if gotNoDecl != wantNoDecl {
		t.Fatalf("References includeDecl=false mismatch:\ngot:\n%s\nwant:\n%s", gotNoDecl, wantNoDecl)
	}

	// Cap at 80 entries.
	capLog := filepath.Join(t.TempDir(), "cap.jsonl")
	capMgr := NewManager(ws, mockEnv(capLog, "COBO_TEST_MOCK_MODE=many-refs"), map[string]ServerConfig{
		"go": mockServerConfig(),
	})
	defer func() { _ = capMgr.Close() }()

	gotCap, err := capMgr.References(ctx, "lib.go", 1, 1, true)
	if err != nil {
		t.Fatalf("References cap: %v", err)
	}
	lines := strings.Split(gotCap, "\n")
	if len(lines) != 81 {
		t.Fatalf("expected 80 reference lines + summary line (81), got %d", len(lines))
	}
	if lines[80] != "... and 5 more" {
		t.Fatalf("unexpected reference truncation line: %q", lines[80])
	}
}

func TestServerReuseAcrossCallsAndJSTSExtensions(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "mock.jsonl")

	if err := os.WriteFile(filepath.Join(ws, "app.ts"), []byte("export const a = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "view.jsx"), []byte("export const v = <div/>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "util.mjs"), []byte("export const u = 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws, mockEnv(logPath), map[string]ServerConfig{
		"typescript": mockServerConfig(),
	})
	defer func() { _ = mgr.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := mgr.Diagnostics(ctx, "app.ts"); err != nil {
		t.Fatalf("app.ts diagnostics: %v", err)
	}
	if _, err := mgr.Definition(ctx, "view.jsx", 1, 1); err != nil {
		t.Fatalf("view.jsx definition: %v", err)
	}
	if _, err := mgr.References(ctx, "util.mjs", 1, 1, true); err != nil {
		t.Fatalf("util.mjs references: %v", err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	logs := readMockLogs(t, logPath)
	if got := countEvent(logs, "initialize"); got != 1 {
		t.Fatalf("expected all JS/TS extensions to share 1 server (initialize == 1), got %d", got)
	}

	langIDs := make(map[string]bool)
	for _, e := range logs {
		if e.Event == "didOpen" {
			langIDs[e.LanguageID] = true
		}
	}
	for _, want := range []string{"typescript", "javascriptreact", "javascript"} {
		if !langIDs[want] {
			t.Fatalf("expected languageID %q in didOpen logs, got %v", want, langIDs)
		}
	}
}

func TestServerToClientRequestsAndCleanClose(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "mock.jsonl")
	if err := os.WriteFile(filepath.Join(ws, "main.py"), []byte("x = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Override keyed by bare extension without leading dot ("py").
	mgr := NewManager(ws, mockEnv(logPath, "COBO_TEST_MOCK_SERVER_REQ=1"), map[string]ServerConfig{
		"py": mockServerConfig(),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	got, err := mgr.Diagnostics(ctx, "main.py")
	if err != nil {
		t.Fatalf("Diagnostics with server-to-client requests: %v", err)
	}
	if got != "No diagnostics reported for main.py." {
		t.Fatalf("unexpected diagnostics: %q", got)
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Close must be idempotent.
	if err := mgr.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	// Calling after Close returns error.
	if _, err := mgr.Diagnostics(ctx, "main.py"); err == nil {
		t.Fatal("expected error calling Diagnostics after Close")
	}

	logs := readMockLogs(t, logPath)
	replies := make(map[string]mockLogEntry)
	for _, e := range logs {
		if e.Event == "client_reply" {
			replies[strings.TrimSpace(string(e.ID))] = e
		}
	}
	for _, id := range []string{"99", `"reg-1"`, "100"} {
		r, ok := replies[id]
		if !ok {
			t.Fatalf("missing client reply for server request id %s (got %v)", id, replies)
		}
		if !r.HasResult || r.ResultRaw != "null" {
			t.Fatalf("expected result:null for id %s, got hasResult=%v raw=%q", id, r.HasResult, r.ResultRaw)
		}
	}
	if countEvent(logs, "shutdown") != 1 {
		t.Fatalf("expected 1 shutdown request, got %d", countEvent(logs, "shutdown"))
	}
	if countEvent(logs, "exit") != 1 {
		t.Fatalf("expected 1 exit notification, got %d", countEvent(logs, "exit"))
	}
}

func TestRestartAfterUnexpectedCrash(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "mock.jsonl")
	marker := filepath.Join(t.TempDir(), "crashed.flag")
	if err := os.WriteFile(filepath.Join(ws, "main.rs"), []byte("fn main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws, mockEnv(logPath,
		"COBO_TEST_MOCK_MODE=crash-once",
		"COBO_TEST_MOCK_CRASH_MARKER="+marker,
	), map[string]ServerConfig{
		"rust": mockServerConfig(),
	})
	defer func() { _ = mgr.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Warm up server so it is considered reused when Definition crashes it.
	if _, err := mgr.Diagnostics(ctx, "main.rs"); err != nil {
		t.Fatalf("warm Diagnostics: %v", err)
	}
	// First Definition triggers simulated crash on reused server -> Manager restarts automatically & succeeds!
	got, err := mgr.Definition(ctx, "main.rs", 1, 4)
	if err != nil {
		t.Fatalf("Definition after crash restart: %v", err)
	}
	if got != "main.rs:1:4: fn main() {}" {
		t.Fatalf("unexpected definition: %q", got)
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	logs := readMockLogs(t, logPath)
	if countEvent(logs, "initialize") != 2 {
		t.Fatalf("expected 2 initialize calls (initial + restart), got %d", countEvent(logs, "initialize"))
	}
}

func TestPathTraversalValidationAndMissingBinary(t *testing.T) {
	ws := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.go")
	if err := os.WriteFile(outsideFile, []byte("package secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "ok.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "disabled.py"), []byte("x = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	symlinkPath := filepath.Join(ws, "escape_link.go")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outsideFile, symlinkPath); err != nil {
			t.Fatal(err)
		}
	}

	const missingBin = "cobo-definitely-nonexistent-lsp-binary-xyz"
	mgr := NewManager(ws, nil, map[string]ServerConfig{
		"go":     {Command: missingBin},
		"python": {Command: ""}, // disabled
	})
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()

	// Path traversal cases.
	for _, tc := range []struct {
		name string
		path string
	}{
		{"dotdot", "../secret.go"},
		{"nested_dotdot", "sub/../../secret.go"},
		{"absolute_escape", outsideFile},
		{"directory", "sub"},
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := mgr.Diagnostics(ctx, tc.path); err == nil {
				t.Fatalf("expected error for path %q, got nil", tc.path)
			}
		})
	}

	if runtime.GOOS != "windows" {
		t.Run("symlink_escape", func(t *testing.T) {
			_, err := mgr.Diagnostics(ctx, "escape_link.go")
			if err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("expected symlink escape error, got %v", err)
			}
		})
	}

	// Invalid 1-based line/col.
	if _, err := mgr.Definition(ctx, "ok.go", 0, 1); err == nil {
		t.Fatal("expected error for line=0")
	}
	if _, err := mgr.References(ctx, "ok.go", 1, 0, true); err == nil {
		t.Fatal("expected error for col=0")
	}

	// Unsupported extension mentions lsp.servers and ~/.cobo/config.json.
	_, err := mgr.Diagnostics(ctx, "notes.txt")
	if err == nil || !strings.Contains(err.Error(), "lsp.servers") || !strings.Contains(err.Error(), "~/.cobo/config.json") {
		t.Fatalf("expected clear unsupported extension error mentioning lsp.servers in ~/.cobo/config.json, got %v", err)
	}

	// Disabled override (empty command).
	_, err = mgr.Diagnostics(ctx, "disabled.py")
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled server error for disabled.py, got %v", err)
	}

	// Missing binary error mentions binary name and lsp.servers in ~/.cobo/config.json.
	_, err = mgr.Diagnostics(ctx, "ok.go")
	if err == nil || !strings.Contains(err.Error(), missingBin) || !strings.Contains(err.Error(), "lsp.servers") || !strings.Contains(err.Error(), "~/.cobo/config.json") {
		t.Fatalf("expected missing binary error mentioning %q and lsp.servers in ~/.cobo/config.json, got %v", missingBin, err)
	}

	// File exceeding 4 MiB is rejected.
	bigFile := filepath.Join(ws, "big.go")
	if err := os.WriteFile(bigFile, bytes.Repeat([]byte("a"), maxFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "big.jsonl")
	bigMgr := NewManager(ws, mockEnv(logPath), map[string]ServerConfig{
		"go": mockServerConfig(),
	})
	defer func() { _ = bigMgr.Close() }()
	_, err = bigMgr.Diagnostics(ctx, "big.go")
	if err == nil || !strings.Contains(err.Error(), "4 MiB") {
		t.Fatalf("expected 4 MiB limit error, got %v", err)
	}
}

func TestUTF16ConversionHelpers(t *testing.T) {
	line := "a😀bé🚀c"
	// 1-based rune columns:
	// 1:'a' (utf16 0), 2:'😀' (utf16 1..2), 3:'b' (utf16 3), 4:'é' (utf16 4), 5:'🚀' (utf16 5..6), 6:'c' (utf16 7)
	cases := []struct {
		col   int
		utf16 int
	}{
		{1, 0},
		{2, 1},
		{3, 3},
		{4, 4},
		{5, 5},
		{6, 7},
		{7, 8},
	}
	for _, tc := range cases {
		if got := colToUTF16(line, tc.col); got != tc.utf16 {
			t.Errorf("colToUTF16(%q, %d) = %d, want %d", line, tc.col, got, tc.utf16)
		}
		if got := utf16ToCol(line, tc.utf16); got != tc.col {
			t.Errorf("utf16ToCol(%q, %d) = %d, want %d", line, tc.utf16, got, tc.col)
		}
	}
	// Surrogate midpoint snaps back to the start of the emoji rune.
	if got := utf16ToCol(line, 2); got != 2 {
		t.Errorf("utf16ToCol midpoint = %d, want 2", got)
	}
}

func TestCloseKillsUnresponsiveServer(t *testing.T) {
	ws := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "hang.jsonl")
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws, mockEnv(logPath, "COBO_TEST_MOCK_MODE=hang-on-shutdown"), map[string]ServerConfig{
		"go": mockServerConfig(),
	})
	if _, err := mgr.Diagnostics(context.Background(), "main.go"); err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}

	start := time.Now()
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Close took too long for hung server: %v", elapsed)
	}
}
