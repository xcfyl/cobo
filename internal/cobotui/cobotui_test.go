package cobotui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

type fixtureBundle struct {
	Snapshot app.Snapshot  `json:"snapshot"`
	Partials []app.Partial `json:"partials"`
	Events   []app.Event   `json:"events"`
}

func TestCommandRegistryDispatchAndCompletionAgree(t *testing.T) {
	seen := make(map[string]bool)
	for _, spec := range MergedSlashCommands([]app.ExtensionCommand{{Name: "/status"}, {Name: "/extra"}}) {
		if seen[spec.Name] {
			t.Fatalf("duplicate completion %s", spec.Name)
		}
		seen[spec.Name] = true
		if spec.Name != "/extra" && findSlashCommand(spec.Name) == nil {
			t.Fatalf("completion has no command handler: %s", spec.Name)
		}
	}
	if !seen["/extra"] || !seen["/status"] {
		t.Fatal("built-in or extension command resolution failed")
	}
	// Verify zero legacy aliases or removed commands leak into slash dispatch.
	removed := []string{
		"/quit", "/q", "/policy", "/setup", "/steer", "/attach",
		"/logs", "/find", "/lang", "/language", "/trust", "/mode",
		"/sidebar", "/info", "/think", "/undo", "/edit",
	}
	for _, old := range removed {
		if findSlashCommand(old) != nil || seen[old] {
			t.Fatalf("removed/alias command %s must not be registered", old)
		}
	}
	modeCases := map[string]string{
		"read":            "read-only",
		"ro":              "read-only",
		"plan":            "read-only",
		"read-only":       "read-only",
		"write":           "workspace-write",
		"sandbox":         "workspace-write",
		"workspace":       "workspace-write",
		"workspace-write": "workspace-write",
		"full":            "full-access",
		"FULL":            "full-access",
		"unrestricted":    "full-access",
		"full-access":     "full-access",
		"":                "",
		"bogus":           "",
	}
	for in, want := range modeCases {
		if got := normalizeModeArg(in); got != want {
			t.Fatalf("normalizeModeArg(%q) = %q, want %q", in, got, want)
		}
	}
}

func loadSessionFixture(t *testing.T) fixtureBundle {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "fixtures", "session_events.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var b fixtureBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	return b
}

func TestFixtureEventReplayParity(t *testing.T) {
	fx := loadSessionFixture(t)
	st := NewSessionState(fx.Snapshot)

	for _, p := range fx.Partials {
		if !st.ApplyPartial(p) {
			t.Fatalf("expected partial rev %d to apply", p.Revision)
		}
	}
	// Stale partial revision must be ignored.
	if st.ApplyPartial(app.Partial{Revision: 1, Text: "stale"}) {
		t.Fatal("stale partial should be rejected")
	}

	var sawWaitingApproval bool
	for _, ev := range fx.Events {
		if !st.ApplyEvent(ev) {
			t.Fatalf("expected event %d (%s) to apply", ev.ID, ev.Type)
		}
		if ev.Type == "run.waiting" {
			if appr := st.PendingApproval(); appr == nil || appr.ID != "appr_1" {
				t.Fatalf("expected pending approval appr_1 at run.waiting, got %+v", appr)
			}
			sawWaitingApproval = true
		}
		// Duplicate replay must be a no-op.
		if st.ApplyEvent(ev) {
			t.Fatalf("duplicate event %d should be ignored", ev.ID)
		}
	}
	if !sawWaitingApproval {
		t.Fatal("fixture did not hit run.waiting with pending approval")
	}

	if st.Snap.After != 27 {
		t.Fatalf("expected after=27, got %d", st.Snap.After)
	}
	if len(st.Snap.Messages) != 6 {
		t.Fatalf("expected 6 messages, got %d", len(st.Snap.Messages))
	}
	if len(st.Snap.Runs) != 1 || st.Snap.Runs[0].State != "completed" {
		t.Fatalf("unexpected runs: %+v", st.Snap.Runs)
	}
	if st.ActiveRun() != nil || st.PendingApproval() != nil {
		t.Fatal("completed fixture should have no active run or pending approval")
	}
	if len(st.Snap.Tools) != 2 || st.ToolByID("call_2").Execution.DurationMs != 12 {
		t.Fatalf("unexpected tools: %+v", st.Snap.Tools)
	}
	if len(st.Snap.Approvals) != 1 || st.Snap.Approvals[0].Scope != "allow_once" {
		t.Fatalf("unexpected approvals: %+v", st.Snap.Approvals)
	}
	if len(st.Snap.Compactions) != 1 || st.Snap.Compactions[0].Through != 4 {
		t.Fatalf("unexpected compactions: %+v", st.Snap.Compactions)
	}
	if len(st.Rewound) != 1 || len(st.Rewound[0].Result.Restored) != 1 || st.Rewound[0].Result.Restored[0] != "main.go" {
		t.Fatalf("unexpected rewound events: %+v", st.Rewound)
	}
	if len(st.Snap.Agents) != 1 || st.Snap.Agents[0].Phase != "completed" {
		t.Fatalf("unexpected agents: %+v", st.Snap.Agents)
	}

	// Context usage: 6000 / 32768 (~18%), cache 4920 / 6000 (82%), not compacted since seq 6 > through 4.
	cu := st.ComputeContextUsage(0)
	if !cu.HasData || cu.Compacted || cu.CachePct != 82 || cu.FooterText != "18% ctx" {
		t.Fatalf("unexpected context usage: %+v", cu)
	}

	// History diff extraction finds main.go (+1 -1).
	changed := st.ChangedFilesFromHistory()
	if len(changed) != 1 || changed[0].Path != "main.go" || changed[0].Added != 1 || changed[0].Removed != 1 {
		t.Fatalf("unexpected changed files: %+v", changed)
	}
}

func TestTrimPreviewUTF8Safe(t *testing.T) {
	chunk := agent.OutputChunk{Stream: agent.Stdout, Text: strings.Repeat("汉", 2000)} // 6000 bytes
	got := trimPreview([]agent.OutputChunk{chunk}, 4096)
	total := 0
	for _, c := range got {
		if !utf8.ValidString(c.Text) {
			t.Fatal("trimPreview split a UTF-8 character")
		}
		total += len(c.Text)
	}
	if total > 4096 || total < 4093 {
		t.Fatalf("unexpected trimmed byte length %d", total)
	}
}

func TestAppendPreviewAndPreviewTailLinesEdgeCases(t *testing.T) {
	// Ring-buffer in-place append stays UTF-8 valid and capped at maxBytes.
	var ring []agent.OutputChunk
	for i := 0; i < 40; i++ {
		ring = appendPreview(ring, []agent.OutputChunk{{
			Stream: agent.Stdout,
			Text:   fmt.Sprintf("行-%02d: %s\n", i, strings.Repeat("测", 40)),
		}}, 512)
	}
	total := 0
	for _, c := range ring {
		if !utf8.ValidString(c.Text) {
			t.Fatal("appendPreview split a UTF-8 character")
		}
		total += len(c.Text)
	}
	if total > 512 || total < 480 {
		t.Fatalf("expected ring bytes within [480,512], got %d", total)
	}

	// previewTailLines handles chunk boundaries, split \r\n, ANSI stripping, and trailing blank lines.
	chunks := []agent.OutputChunk{
		{Text: "line1\nline2\r"},
		{Text: "\nline3-part"},
		{Text: "A\r\n\x1b[32mline4\x1b[0m\r\n\n"},
	}
	lines := previewTailLines(chunks, 2)
	if len(lines) != 2 || lines[0] != "line3-partA" || lines[1] != "line4" {
		t.Fatalf("unexpected tail lines: %#v", lines)
	}
	if got := previewTailLines([]agent.OutputChunk{{Text: "\r\n\n"}}, 2); len(got) != 0 {
		t.Fatalf("expected empty tail for whitespace-only newlines, got %#v", got)
	}
	if got := previewTailLines([]agent.OutputChunk{{Text: "single-line"}}, 3); len(got) != 1 || got[0] != "single-line" {
		t.Fatalf("unexpected single-line result: %#v", got)
	}
}

func TestCommandsExtensionsAttachmentsAndPrefs(t *testing.T) {
	canonical := []string{
		"/new", "/clear", "/sessions", "/rename", "/compact", "/fork", "/rewind", "/copy", "/export",
		"/model", "/effort", "/plan", "/goal", "/review", "/init", "/btw",
		"/permission", "/add-dir", "/diff", "/worktree",
		"/memory", "/skills", "/mcp", "/agents", "/extensions", "/triggers",
		"/status", "/context", "/cost", "/doctor", "/daemon", "/reload", "/config", "/theme", "/editor", "/help", "/exit",
	}
	if len(canonical) != 37 {
		t.Fatalf("expected 37 canonical slash commands, got %d", len(canonical))
	}
	ext := []app.ExtensionCommand{
		{Name: "/deploy", Description: "发布流程", Prompt: "Deploy {{args}} carefully"},
		{Name: "/diff", Description: "duplicate ignored", Prompt: "nope"},
	}
	merged := MergedSlashCommands(ext)
	seen := map[string]int{}
	for _, c := range merged {
		seen[c.Name]++
	}
	for _, name := range canonical {
		if seen[name] != 1 {
			t.Fatalf("canonical command %s count=%d", name, seen[name])
		}
	}
	if len(merged) != len(canonical)+1 {
		t.Fatalf("expected exactly %d built-in + 1 extension commands, got %d", len(canonical), len(merged))
	}
	if seen["/deploy"] != 1 {
		t.Fatal("missing merged extension command /deploy")
	}
	if exp, ok := ExpandExtensionCommand("/deploy staging", ext); !ok || exp != "Deploy staging carefully" {
		t.Fatalf("unexpected expansion: ok=%v exp=%q", ok, exp)
	}

	tmp := t.TempDir()
	img := filepath.Join(tmp, "shot.png")
	if err := os.WriteFile(img, []byte{0x89, 'P', 'N', 'G'}, 0o600); err != nil {
		t.Fatal(err)
	}
	att, label, err := LoadImageAttachment(tmp, "shot.png")
	if err != nil || label != "shot.png" || att.MimeType != "image/png" || att.Data == "" {
		t.Fatalf("unexpected image load: att=%+v label=%q err=%v", att, label, err)
	}
	if _, _, err := LoadImageAttachment(tmp, "notes.txt"); err == nil {
		t.Fatal("expected unsupported extension error")
	}

	// Prefs round-trip.
	want := Prefs{ThemeID: "leica-slate", Transparent: true, SideOpen: boolPtr(false), SplitDiff: boolPtr(true)}
	if err := SavePrefs(tmp, want); err != nil {
		t.Fatalf("save prefs: %v", err)
	}
	got := LoadPrefs(tmp)
	if got.ThemeID != "leica-slate" || !got.Transparent || got.SideOpen == nil || *got.SideOpen {
		t.Fatalf("unexpected loaded prefs: %+v", got)
	}
}

func TestClientEndpointValidationAndSSE(t *testing.T) {
	home := t.TempDir()
	// Reject non-loopback endpoint.json for safety.
	bad := `{"url":"http://example.com:9000","token":"` + strings.Repeat("a", 64) + `"}`
	_ = os.WriteFile(filepath.Join(home, "endpoint.json"), []byte(bad), 0o600)
	cliBad := NewClient(home, "", "")
	if err := cliBad.Health(context.Background()); err == nil {
		t.Fatal("expected non-loopback endpoint.json to be rejected")
	}

	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tok {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/daemon/health":
			_, _ = w.Write([]byte(`{"ready":true}`))
		case "/v1/sessions/s1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, ": connected\n\n")
			_, _ = fmt.Fprint(w, "event: partial\ndata: {\"runId\":\"r1\",\"phase\":\"streaming\",\"text\":\"hi\",\"revision\":2}\n\n")
			_, _ = fmt.Fprint(w, "id: 5\ndata: {\"id\":5,\"runId\":\"r1\",\"type\":\"message.added\",\"data\":{\"seq\":1,\"role\":\"assistant\",\"text\":\"done\"}}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewClient("", srv.URL, tok)
	if err := cli.Health(context.Background()); err != nil {
		t.Fatalf("health failed: %v", err)
	}
	var gotPartials []app.Partial
	var gotEvents []app.Event
	err := cli.StreamSessionEvents(context.Background(), "s1", 0,
		func(ev app.Event) { gotEvents = append(gotEvents, ev) },
		func(p app.Partial) { gotPartials = append(gotPartials, p) },
	)
	if err != nil {
		t.Fatalf("stream failed: %v", err)
	}
	if len(gotPartials) != 1 || gotPartials[0].Text != "hi" || len(gotEvents) != 1 || gotEvents[0].ID != 5 {
		t.Fatalf("unexpected SSE output: partials=%+v events=%+v", gotPartials, gotEvents)
	}
}

func TestHeadlessRootApprovalCardAndLeaderPrefs(t *testing.T) {
	fx := loadSessionFixture(t)
	st := NewSessionState(fx.Snapshot)
	// Replay through event 12 (run.waiting with pending approval appr_1).
	for _, ev := range fx.Events[:12] {
		st.ApplyEvent(ev)
	}

	var mu sync.Mutex
	var gotAns *app.ApprovalAnswer
	answered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/approvals/appr_1":
			var ans app.ApprovalAnswer
			_ = json.NewDecoder(r.Body).Decode(&ans)
			mu.Lock()
			gotAns = &ans
			mu.Unlock()
			select {
			case answered <- struct{}{}:
			default:
			}
			_, _ = w.Write([]byte(`{"id":"appr_1","approve":false,"scope":"deny"}`))
		case "/v1/sessions/sess_1/diff":
			_, _ = w.Write([]byte(`{"diff":"--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,2 @@\n keep\n-a - b\n+a + b\n"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	cli := NewClient(home, srv.URL, "tok")
	root := NewRoot(cli, Options{HomeDir: home, URL: srv.URL, Token: "tok"})
	defer root.Close()
	root.SetSnapshot(st.Snap)

	km := BuildKeymap()
	h := testkit.New(120, 30, root, theme.Default(false), km)
	h.App.OnAction(root.HandleAction)

	plain := h.PlainText()
	if !strings.Contains(plain, "◇ Approval") || !strings.Contains(plain, "main.go") || !strings.Contains(plain, "01") {
		t.Fatalf("expected morphed Chronicle Tape approval dock and turn anchor:\n%s", plain)
	}

	// Typing directly on approval card selects option 4 (deny) with guidance note.
	h.Type("use const")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	select {
	case <-answered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for AnswerApproval POST")
	}
	mu.Lock()
	ans := gotAns
	mu.Unlock()
	if ans == nil || ans.Approve || ans.Scope != "deny" || ans.Note != "use const" {
		t.Fatalf("unexpected approval answer: %+v", ans)
	}

	// Leader chord Ctrl+X b toggles on-demand Session Inspector overlay and persists preference.
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "x", Mod: input.ModCtrl})
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "b"})
	if !root.sideOpen || !h.App.HasOverlay() {
		t.Fatalf("expected Ctrl+X b to open Session Inspector overlay: sideOpen=%v hasOverlay=%v", root.sideOpen, h.App.HasOverlay())
	}
	prefs := LoadPrefs(home)
	if prefs.SideOpen == nil || !*prefs.SideOpen {
		t.Fatalf("expected persisted sideOpen=true while inspector open, got %+v", prefs)
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})
	if root.sideOpen || h.App.HasOverlay() {
		t.Fatal("expected Esc to close inspector overlay")
	}

	// Replay remaining events and verify full completed Chronicle Tape renders cleanly.
	for _, ev := range fx.Events[12:] {
		root.state.ApplyEvent(ev)
	}
	h.App.StepFrame(h.Now.Add(50*time.Millisecond), true)
	doneText := h.PlainText()
	if !strings.Contains(doneText, "Fixed and verified.") || !strings.Contains(doneText, "Context compacted") || !strings.Contains(doneText, "Rewound") {
		t.Fatalf("missing expected transcript markers:\n%s", doneText)
	}
	if strings.Contains(doneText, "No session edits") || strings.Contains(doneText, "· idle") {
		t.Fatalf("Chronicle Tape must never display idle dashboard placeholders:\n%s", doneText)
	}
}

func TestSinglePulseSuppressesDuplicateRunningRow(t *testing.T) {
	snap := app.Snapshot{
		Session: app.Session{ID: "s_run", Title: "dev", Workspace: "/Users/dev", Mode: "workspace-write"},
		Messages: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "查看一下当前目录？"}},
			{Seq: 2, Message: agent.Message{
				Role: "assistant",
				Calls: []agent.Call{
					{ID: "c1", Name: "shell", Args: json.RawMessage(`{"command":"ls -la /Users/dev"}`)},
				},
			}},
		},
		Tools: []app.ToolRecord{{ID: "c1", Name: "shell", RunID: "r1", State: "running"}},
		Runs:  []app.Run{{ID: "r1", State: "running", Model: "deepseek-flash"}},
	}
	root := NewRoot(nil, Options{HomeDir: t.TempDir()})
	defer root.Close()
	root.SetSnapshot(snap)
	h := testkit.New(110, 22, root, theme.Default(false), BuildKeymap())
	plain := h.PlainText()
	if !strings.Contains(plain, "ls -la /Users/dev") {
		t.Fatalf("expected active command row:\n%s", plain)
	}
	if strings.Contains(plain, "执行中") || strings.Contains(plain, "思考中") || strings.Contains(plain, "running") {
		t.Fatalf("must suppress redundant running/spinner status rows when a tool is active:\n%s", plain)
	}
}

func TestS1LayeredCtrlCReasoningCopyFindImageDropHistoryAndOSC(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	imgPath := filepath.Join(ws, "shot 1.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Prompt history persistence round-trip.
	if err := SavePromptHistory(home, []string{"alpha", "beta"}); err != nil {
		t.Fatal(err)
	}
	gotHist := LoadPromptHistory(home)
	if len(gotHist) != 2 || gotHist[0] != "alpha" || gotHist[1] != "beta" {
		t.Fatalf("unexpected persisted history: %+v", gotHist)
	}

	// 2. Dropped image path detection (Finder escaped space + file:// URL + reject non-image).
	escaped := strings.ReplaceAll(imgPath, " ", `\ `)
	if p, ok := DetectDroppedImagePath(ws, escaped); !ok || p != imgPath {
		t.Fatalf("failed to detect escaped image path %q -> %q (%v)", escaped, p, ok)
	}
	if p, ok := DetectDroppedImagePath(ws, "file://"+strings.ReplaceAll(imgPath, " ", "%20")); !ok || p != imgPath {
		t.Fatalf("failed to detect file:// image URL -> %q (%v)", p, ok)
	}
	if _, ok := DetectDroppedImagePath(ws, "hello world"); ok {
		t.Fatal("plain text must not match dropped image path")
	}

	// 3. Markdown code block extraction.
	md := "Intro\n```go\nfmt.Println(1)\n```\nMid\n~~~sh\necho hi\n~~~\n"
	blocks := ExtractCodeBlocks(md)
	if len(blocks) != 2 || blocks[0] != "fmt.Println(1)" || blocks[1] != "echo hi" {
		t.Fatalf("unexpected code blocks: %+v", blocks)
	}

	// 4. Headless Root: foldable reasoning (Ctrl+R), /find (Ctrl+F), Home/End,
	//    transcript row cache reuse, OSC 2 title, image paste auto-attach, and layered Ctrl+C.
	msgs := []agent.Entry{
		{Seq: 1, Message: agent.Message{Role: "user", Text: "Explain alpha_needle"}},
		{Seq: 2, Message: agent.Message{
			Role:      "assistant",
			Reasoning: strings.Repeat("thinking step detail ", 8) + "\nDEEP_TAIL_REASONING_MARKER",
			Text:      "Here is code:\n```go\npackage main\n```",
		}},
	}
	for i := 3; i <= 24; i++ {
		msgs = append(msgs, agent.Entry{Seq: int64(i), Message: agent.Message{
			Role: "assistant",
			Text: fmt.Sprintf("Filler paragraph #%d so transcript overflows viewport.", i),
		}})
	}
	snap := app.Snapshot{
		Session:  app.Session{ID: "s_s1", Title: "s1", Workspace: ws, Mode: "workspace-write"},
		Messages: msgs,
		Runs:     []app.Run{{ID: "r1", State: "completed", Model: "deepseek-chat"}},
	}
	root := NewRoot(nil, Options{HomeDir: home})
	defer root.Close()
	root.SetSnapshot(snap)
	h := testkit.New(100, 18, root, theme.Default(false), BuildKeymap())
	h.App.OnAction(root.HandleAction)

	// OSC 2 terminal title emitted.
	if !strings.Contains(string(h.Term.Written()), "\x1b]2;cobo · ") {
		t.Fatalf("expected OSC 2 title emitted on first frame")
	}

	// Transcript projection reuses exact backing block slice across unchanged repaints.
	blks := root.Shell().Transcript().Blocks()
	if !root.projValid || len(blks) == 0 {
		t.Fatal("expected transcript blocks populated")
	}
	firstPtr := &blks[0]
	h.App.StepFrame(h.Now.Add(100*time.Millisecond), true)
	if &root.Shell().Transcript().Blocks()[0] != firstPtr {
		t.Fatal("expected transcript blocks reused on unchanged repaint")
	}

	// Home jumps to top where seq 2 shows whisper-quiet ◇ Thought (never completely hidden,
	// and never leaking raw CoT text); Ctrl+R unfolds full reasoning globally!
	h.Press(input.KeyEvent{Code: input.KeyHome})
	if root.Shell().Transcript().AtBottom() {
		t.Fatal("expected Home on empty composer to scroll to top")
	}
	topPlain := h.PlainText()
	if !strings.Contains(topPlain, "◇ Thought") || strings.Contains(topPlain, "DEEP_TAIL_REASONING_MARKER") {
		t.Fatalf("expected quiet ◇ Thought anchor with raw CoT collapsed in default mode:\n%s", topPlain)
	}
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "r", Mod: input.ModCtrl})
	if !root.Shell().Transcript().ShowReasoning() || !strings.Contains(h.PlainText(), "◈ Thought") || !strings.Contains(h.PlainText(), "DEEP_TAIL_REASONING_MARKER") {
		t.Fatalf("expected Ctrl+R X-Ray mode to expand reasoning:\n%s", h.PlainText())
	}

	// End jumps back to bottom.
	h.Press(input.KeyEvent{Code: input.KeyEnd})
	if !root.Shell().Transcript().AtBottom() {
		t.Fatal("expected End on empty composer to jump back to bottom")
	}

	// Ctrl+F opens in-session /find dialog, typing filters, Enter jumps straight to seq 1!
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "f", Mod: input.ModCtrl})
	if !h.App.HasOverlay() {
		t.Fatal("expected Ctrl+F to open /find overlay")
	}
	h.Type("alpha_needle")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	if h.App.HasOverlay() || root.Shell().Transcript().AtBottom() {
		t.Fatalf("expected /find Enter to close overlay and jump to seq 1 (atBottom=%v)", root.Shell().Transcript().AtBottom())
	}

	// Drag-pasting an image path auto-attaches instead of inserting raw path text.
	h.Paste(escaped)
	if len(root.attachments) != 1 || !root.composer.Buf.Empty() {
		t.Fatalf("expected auto-attached image, got attachments=%d buf=%q", len(root.attachments), root.composer.Buf.Text())
	}

	// /copy code 1 extracts latest fenced block and triggers toast.
	h.Type("/copy code 1")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Advance(200 * time.Millisecond)
	if !strings.Contains(h.PlainText(), "Copied code block #1") {
		t.Fatalf("expected /copy code 1 toast:\n%s", h.PlainText())
	}

	// Layered Ctrl+C:
	// (a) With overlay open -> closes overlay, does NOT quit.
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "p", Mod: input.ModCtrl})
	if !h.App.HasOverlay() {
		t.Fatal("expected palette open")
	}
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "c", Mod: input.ModCtrl})
	if h.App.HasOverlay() || h.App.Quitting() {
		t.Fatal("Ctrl+C with overlay must close overlay without quitting")
	}

	// (b) With non-empty draft -> clears draft, does NOT quit.
	h.Type("important draft")
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "c", Mod: input.ModCtrl})
	if !root.composer.Buf.Empty() || h.App.Quitting() {
		t.Fatal("Ctrl+C with draft must clear draft without quitting")
	}

	// (c) Single Ctrl+C on empty draft -> warns, does NOT quit; second within 1.2s -> quits!
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "c", Mod: input.ModCtrl})
	if h.App.Quitting() {
		t.Fatal("single Ctrl+C on empty draft must warn before quitting")
	}
	h.Advance(300 * time.Millisecond)
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "c", Mod: input.ModCtrl})
	if !h.App.Quitting() {
		t.Fatal("second Ctrl+C within 1.2s must quit cleanly")
	}
}

func TestLanguageDefaultEnglishAndLiveSwitchPersistence(t *testing.T) {
	t.Setenv("COBO_LANG", "")
	home := t.TempDir()
	tok := strings.Repeat("d", 64)
	patchDone := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/config" {
			var req struct {
				Patch map[string]any `json:"patch"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			_, _ = config.PatchFile(config.GlobalPath(home), req.Patch, 0o600)
			res, _ := config.Load(config.LoadOptions{HomeDir: home})
			_ = json.NewEncoder(w).Encode(res)
			if v, ok := req.Patch["ui.language"].(string); ok {
				patchDone <- v
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cli := NewClient(home, srv.URL, tok)
	root := NewRoot(cli, Options{HomeDir: home})
	defer root.Close()
	root.started = true // keep unit test offline from bootstrap SSE while exercising PATCH /v1/config
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_lang", Title: "cobo", Workspace: "/tmp/proj", Mode: "workspace-write"},
	})
	h := testkit.New(100, 24, root, theme.Default(false), BuildKeymap())
	h.App.OnAction(root.HandleAction)

	// Default locale must be English with clean international copy.
	if plain := h.PlainText(); !strings.Contains(plain, "? help") || !strings.Contains(plain, "Ask anything") {
		t.Fatalf("expected English default UI:\n%s", plain)
	}

	// Open Language picker via Command Palette (Ctrl+P -> Language), select Simplified Chinese, and persist via PATCH /v1/config.
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "p", Mod: input.ModCtrl})
	h.Type("Language")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Advance(50 * time.Millisecond)
	h.Press(input.KeyEvent{Code: input.KeyDown})
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Advance(50 * time.Millisecond)
	if plain := h.PlainText(); !strings.Contains(plain, "? 快捷键") || !strings.Contains(plain, "已切换为简体中文") {
		t.Fatalf("expected instant Chinese switch via palette Language picker:\n%s", plain)
	}
	select {
	case got := <-patchDone:
		if got != "zh" {
			t.Fatalf("expected PATCH ui.language=zh, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for PATCH /v1/config ui.language=zh")
	}
	if got := LoadPrefs(home).Language; got != "zh" {
		t.Fatalf("expected persisted ui.language=zh, got %q", got)
	}

	// Reloading a new Root from the same home restores Chinese automatically.
	root2 := NewRoot(cli, Options{HomeDir: home})
	defer root2.Close()
	root2.started = true
	root2.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_lang2", Title: "cobo", Workspace: "/tmp/proj", Mode: "workspace-write"},
	})
	h2 := testkit.New(100, 24, root2, theme.Default(false), BuildKeymap())
	h2.App.OnAction(root2.HandleAction)
	if plain := h2.PlainText(); !strings.Contains(plain, "? 快捷键") {
		t.Fatalf("expected persisted Chinese locale restored on restart:\n%s", plain)
	}

	// Switch back to English via Command Palette (Ctrl+P -> 界面语言) and verify persistence.
	h2.Press(input.KeyEvent{Code: input.KeyText, Text: "p", Mod: input.ModCtrl})
	h2.Type("界面语言")
	h2.Press(input.KeyEvent{Code: input.KeyEnter})
	h2.Advance(50 * time.Millisecond)
	h2.Press(input.KeyEvent{Code: input.KeyUp})
	h2.Press(input.KeyEvent{Code: input.KeyEnter})
	h2.Advance(50 * time.Millisecond)
	select {
	case got := <-patchDone:
		if got != "en" {
			t.Fatalf("expected PATCH ui.language=en, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for PATCH /v1/config ui.language=en")
	}
	if plain := h2.PlainText(); !strings.Contains(plain, "? help") || LoadPrefs(home).Language != "en" {
		t.Fatalf("expected English language restore and persist:\n%s", plain)
	}
}
