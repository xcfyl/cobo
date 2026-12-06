package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/cobotui"
)

// tuiRunner is swapped in unit tests to verify default/flag routing without a TTY.
var tuiRunner = cobotui.Run

const (
	ExitCompleted = 0
	ExitFailed    = 1
	ExitUsage     = 2
	ExitApproval  = 3
	ExitCancelled = 4
	ExitDaemon    = 5
)

type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return e.Message }

type client struct {
	baseURL string
	token   string
	http    *http.Client
}

func resolveEndpoint(homeDir, rawURL, rawToken string) (client, error) {
	if strings.TrimSpace(rawURL) != "" {
		return client{
			baseURL: strings.TrimRight(strings.TrimSpace(rawURL), "/"),
			token:   strings.TrimSpace(rawToken),
			http:    &http.Client{},
		}, nil
	}
	dir := strings.TrimSpace(homeDir)
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("COBO_HOME"))
	}
	if dir == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return client{}, err
		}
		dir = filepath.Join(h, "Library", "Application Support", "Cobo")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "endpoint.json"))
	if err != nil {
		return client{}, fmt.Errorf("cannot connect to cobod (%s/endpoint.json): %w", dir, err)
	}
	var ep struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &ep); err != nil || ep.URL == "" || ep.Token == "" {
		return client{}, errors.New("invalid cobod endpoint.json")
	}
	return client{
		baseURL: strings.TrimRight(ep.URL, "/"),
		token:   ep.Token,
		http:    &http.Client{},
	}, nil
}

func (c client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+"/v1"+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var problem struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &problem)
		msg := strings.TrimSpace(problem.Error)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
		}
		return &apiError{Status: resp.StatusCode, Message: msg}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

type execResult struct {
	Type      string        `json:"type"`
	SessionID string        `json:"sessionId"`
	RunID     string        `json:"runId"`
	State     string        `json:"state"`
	Text      string        `json:"text,omitempty"`
	Error     string        `json:"error,omitempty"`
	Usage     *app.RunUsage `json:"usage,omitempty"`
	ExitCode  int           `json:"exitCode"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runCLI(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return runTUI(nil, stderr)
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage(stderr)
		return ExitUsage
	}
	if strings.HasPrefix(args[0], "-") {
		return runTUI(args, stderr)
	}
	switch args[0] {
	case "tui":
		return runTUI(args[1:], stderr)
	case "exec":
		return runExec(ctx, args[1:], stdin, stdout, stderr)
	case "run":
		return runExisting(ctx, args[1:], stdin, stdout, stderr)
	case "mcp":
		return runMCP(ctx, args[1:], stdout, stderr)
	case "extensions":
		return runExtensions(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printUsage(stderr)
		return ExitUsage
	}
}

func runTUI(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sessionID := fs.String("session", "", "Attach directly to an existing session ID")
	workspace := fs.String("workspace", "", "Workspace directory when selecting or creating a session")
	fs.StringVar(workspace, "C", "", "Workspace directory (shorthand)")
	home := fs.String("home", "", "Override COBO_HOME directory")
	daemonURL := fs.String("url", "", "Direct cobod base URL")
	token := fs.String("token", "", "Direct cobod bearer token")
	themeID := fs.String("theme", "", "Theme ID (phosphor-moss, paper-draft, graphite-amber, titanium-mono, vesper-ember, obsidian-lens)")
	transparent := fs.Bool("transparent", false, "Enable transparent glass canvas")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q (use `cobo exec` for headless prompts)\n", fs.Arg(0))
		return ExitUsage
	}
	var transOverride *bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "transparent" {
			v := *transparent
			transOverride = &v
		}
	})
	if err := tuiRunner(cobotui.Options{
		HomeDir:     *home,
		URL:         *daemonURL,
		Token:       *token,
		SessionID:   *sessionID,
		Workspace:   *workspace,
		ThemeID:     *themeID,
		Transparent: transOverride,
	}); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitFailed
	}
	return ExitCompleted
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  cobo [tui] [flags]                   Launch the interactive pure-Go TUI (default)
  cobo exec [flags] "<prompt>"         Create a session and execute a headless run
  cobo run --session ID [flags] "<p>"  Continue an existing session headlessly
  cobo mcp health [flags]              Check health of global + project MCP servers
  cobo extensions [flags]              List discovered global + project extensions

Interactive TUI flags:
  --session ID       Attach directly to an existing session
  --workspace, -C    Workspace directory for session lookup/creation
  --theme ID         Override theme (phosphor-moss|paper-draft|graphite-amber|titanium-mono|vesper-ember|obsidian-lens)
  --transparent      Enable transparent glass canvas
  --home DIR         Override COBO_HOME directory
  --url / --token    Connect directly to a cobod endpoint

Exit codes:
  0  completed
  1  failed or interrupted
  2  invalid usage or bad request
  3  paused waiting for approval (without --auto-approve)
  4  cancelled or timed out
  5  cobod unreachable or unauthorized`)
}

func readPrompt(posArgs []string, stdin io.Reader) (string, error) {
	if len(posArgs) == 1 && posArgs[0] == "-" {
		raw, err := io.ReadAll(io.LimitReader(stdin, 2<<20))
		return strings.TrimSpace(string(raw)), err
	}
	if len(posArgs) > 0 {
		return strings.TrimSpace(strings.Join(posArgs, " ")), nil
	}
	if f, ok := stdin.(*os.File); ok {
		if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return "", errors.New("provide a prompt argument or pipe input via stdin")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 2<<20))
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "", errors.New("prompt is empty")
	}
	return text, nil
}

func mapErrExit(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		switch {
		case ae.Status == http.StatusBadRequest:
			return ExitUsage
		case ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden:
			return ExitDaemon
		default:
			return ExitFailed
		}
	}
	return ExitDaemon
}

func runExec(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	workspace := fs.String("workspace", cwd, "Workspace directory")
	fs.StringVar(workspace, "C", cwd, "Workspace directory (shorthand)")
	title := fs.String("title", "", "Optional session title")
	mode := fs.String("mode", "workspace-write", "Execution mode (read-only, workspace-write, full-access)")
	modelName := fs.String("model", "", "Optional model profile ID or name")
	worktree := fs.Bool("worktree", false, "Create an isolated Git worktree for this session")
	jsonOut := fs.Bool("json", false, "Stream structured JSONL events and final summary to stdout")
	autoApprove := fs.Bool("auto-approve", false, "Automatically approve policy prompts during headless execution")
	timeout := fs.Duration("timeout", 15*time.Minute, "Maximum execution time")
	home := fs.String("home", "", "Override COBO_HOME directory")
	daemonURL := fs.String("url", "", "Direct cobod base URL")
	token := fs.String("token", "", "Direct cobod bearer token")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	prompt, err := readPrompt(fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitUsage
	}

	c, err := resolveEndpoint(*home, *daemonURL, *token)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitDaemon
	}

	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	var sess app.Session
	if err := c.doJSON(runCtx, http.MethodPost, "/sessions", map[string]any{
		"workspace": *workspace,
		"title":     *title,
		"profileId": *modelName,
		"mode":      *mode,
		"worktree":  *worktree,
	}, &sess); err != nil {
		fmt.Fprintln(stderr, "error creating session:", err)
		return mapErrExit(err)
	}

	var run app.Run
	if err := c.doJSON(runCtx, http.MethodPost, "/sessions/"+sess.ID+"/runs", map[string]any{
		"submissionId": "cli-" + agent.ID(),
		"input":        prompt,
	}, &run); err != nil {
		fmt.Fprintln(stderr, "error submitting run:", err)
		return mapErrExit(err)
	}

	return watchRun(runCtx, c, sess.ID, run.ID, 0, *jsonOut, *autoApprove, stdout, stderr)
}

func runExisting(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sessionID := fs.String("session", "", "Existing session ID")
	fs.StringVar(sessionID, "s", "", "Existing session ID (shorthand)")
	steer := fs.Bool("steer", false, "Send as steering input if a run is already active")
	followup := fs.Bool("followup", false, "Send as follow-up input if a run is already active")
	jsonOut := fs.Bool("json", false, "Stream structured JSONL events and final summary to stdout")
	autoApprove := fs.Bool("auto-approve", false, "Automatically approve policy prompts")
	timeout := fs.Duration("timeout", 15*time.Minute, "Maximum execution time")
	home := fs.String("home", "", "Override COBO_HOME directory")
	daemonURL := fs.String("url", "", "Direct cobod base URL")
	token := fs.String("token", "", "Direct cobod bearer token")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if strings.TrimSpace(*sessionID) == "" {
		fmt.Fprintln(stderr, "error: --session is required")
		return ExitUsage
	}
	prompt, err := readPrompt(fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitUsage
	}

	c, err := resolveEndpoint(*home, *daemonURL, *token)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitDaemon
	}

	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	var snap app.Snapshot
	if err := c.doJSON(runCtx, http.MethodGet, "/sessions/"+*sessionID, nil, &snap); err != nil {
		fmt.Fprintln(stderr, "error loading session:", err)
		return mapErrExit(err)
	}

	var runID string
	if len(snap.Runs) > 0 {
		last := snap.Runs[len(snap.Runs)-1]
		if (last.State == "queued" || last.State == "running" || last.State == "waiting") && (*steer || *followup) {
			kind := "followup"
			if *steer {
				kind = "steering"
			}
			if err := c.doJSON(runCtx, http.MethodPost, "/runs/"+last.ID+"/inputs", map[string]any{
				"submissionId": "cli-" + agent.ID(),
				"input":        prompt,
				"kind":         kind,
			}, nil); err != nil {
				fmt.Fprintln(stderr, "error sending input:", err)
				return mapErrExit(err)
			}
			runID = last.ID
		}
	}
	if runID == "" {
		var run app.Run
		if err := c.doJSON(runCtx, http.MethodPost, "/sessions/"+*sessionID+"/runs", map[string]any{
			"submissionId": "cli-" + agent.ID(),
			"input":        prompt,
		}, &run); err != nil {
			fmt.Fprintln(stderr, "error submitting run:", err)
			return mapErrExit(err)
		}
		runID = run.ID
	}

	return watchRun(runCtx, c, *sessionID, runID, snap.After, *jsonOut, *autoApprove, stdout, stderr)
}

func watchRun(ctx context.Context, c client, sessionID, runID string, after int64, jsonOut, autoApprove bool, stdout, stderr io.Writer) int {
	emitJSON := func(v any) {
		raw, err := json.Marshal(v)
		if err == nil {
			_, _ = stdout.Write(append(raw, '\n'))
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/v1/sessions/%s/events?after=%d", c.baseURL, sessionID, after), nil)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitDaemon
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		fmt.Fprintln(stderr, "error streaming events:", err)
		return ExitDaemon
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "error streaming events: HTTP %d\n", resp.StatusCode)
		return ExitDaemon
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var (
		eventKind  string
		dataLines  []string
		lastText   string
		lastUsage  *app.RunUsage
		finalState string
		finalError string
	)

	finish := func(code int, state, errMsg string) int {
		res := execResult{
			Type:      "exec.result",
			SessionID: sessionID,
			RunID:     runID,
			State:     state,
			Text:      lastText,
			Error:     errMsg,
			Usage:     lastUsage,
			ExitCode:  code,
		}
		if jsonOut {
			emitJSON(res)
		} else {
			if strings.TrimSpace(lastText) != "" {
				fmt.Fprintln(stdout, lastText)
			}
			if errMsg != "" {
				fmt.Fprintln(stderr, "error:", errMsg)
			}
		}
		return code
	}

	processBlock := func() (done bool, code int) {
		if len(dataLines) == 0 {
			eventKind = ""
			return false, 0
		}
		body := strings.Join(dataLines, "\n")
		isPartial := eventKind == "partial"
		eventKind = ""
		dataLines = nil
		if isPartial {
			return false, 0
		}
		var ev app.Event
		if err := json.Unmarshal([]byte(body), &ev); err != nil {
			return false, 0
		}
		if jsonOut {
			emitJSON(ev)
		}
		if ev.RunID != "" && ev.RunID != runID {
			return false, 0
		}
		switch ev.Type {
		case "message.added":
			var entry agent.Entry
			if json.Unmarshal(ev.Data, &entry) == nil && entry.Role == "assistant" && strings.TrimSpace(entry.Text) != "" {
				lastText = entry.Text
			}
		case "run.usage":
			var u app.RunUsage
			if json.Unmarshal(ev.Data, &u) == nil {
				lastUsage = &u
			}
		case "tool.started":
			if !jsonOut {
				var rec app.ToolRecord
				if json.Unmarshal(ev.Data, &rec) == nil {
					fmt.Fprintf(stderr, "[tool] %s\n", rec.Name)
				}
			}
		case "approval.requested":
			var appr app.Approval
			if json.Unmarshal(ev.Data, &appr) == nil && appr.RunID == runID {
				if autoApprove {
					if err := c.doJSON(ctx, http.MethodPost, "/approvals/"+appr.ID, app.ApprovalAnswer{
						Approve: true,
						Scope:   "allow_once",
						Note:    "auto-approved by cobo headless CLI",
					}, nil); err != nil && !jsonOut {
						fmt.Fprintf(stderr, "[approval] auto-approve failed: %v\n", err)
					}
				} else if !jsonOut {
					fmt.Fprintf(stderr, "[approval required] tool=%s reason=%s\n", appr.Tool, appr.Reason)
				}
			}
		case "run.waiting":
			if !autoApprove {
				return true, finish(ExitApproval, "waiting", "run paused waiting for approval (pass --auto-approve to allow in headless mode)")
			}
		case "run.completed":
			var r app.Run
			if json.Unmarshal(ev.Data, &r) == nil {
				if r.Usage != nil {
					lastUsage = r.Usage
				}
				finalState = r.State
			}
			return true, finish(ExitCompleted, "completed", "")
		case "run.failed", "run.interrupted":
			var r app.Run
			if json.Unmarshal(ev.Data, &r) == nil {
				if r.Usage != nil {
					lastUsage = r.Usage
				}
				finalState, finalError = r.State, r.Error
			}
			return true, finish(ExitFailed, finalState, finalError)
		case "run.cancelled":
			var r app.Run
			if json.Unmarshal(ev.Data, &r) == nil {
				if r.Usage != nil {
					lastUsage = r.Usage
				}
				finalState, finalError = r.State, r.Error
			}
			return true, finish(ExitCancelled, "cancelled", finalError)
		}
		return false, 0
	}

	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if done, code := processBlock(); done {
				return code
			}
		case strings.HasPrefix(line, "event: "):
			eventKind = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
		case strings.HasPrefix(line, "data: "):
			dataLines = append(dataLines, strings.TrimPrefix(line, "data: "))
		}
	}
	if ctx.Err() != nil {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = c.doJSON(cancelCtx, http.MethodPost, "/runs/"+runID+"/cancel", nil, nil)
		cancel()
		return finish(ExitCancelled, "cancelled", ctx.Err().Error())
	}
	if err := scanner.Err(); err != nil {
		return finish(ExitDaemon, "error", err.Error())
	}
	return finish(ExitFailed, "unknown", "event stream ended before run reached terminal state")
}

func runMCP(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "health" {
		fmt.Fprintln(stderr, "usage: cobo mcp health [--workspace DIR] [--session ID] [--json]")
		return ExitUsage
	}
	fs := flag.NewFlagSet("mcp health", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	workspace := fs.String("workspace", cwd, "Workspace directory")
	sessionID := fs.String("session", "", "Optional session ID")
	jsonOut := fs.Bool("json", false, "Output JSON")
	home := fs.String("home", "", "Override COBO_HOME directory")
	daemonURL := fs.String("url", "", "Direct cobod base URL")
	token := fs.String("token", "", "Direct cobod bearer token")
	if err := fs.Parse(args[1:]); err != nil {
		return ExitUsage
	}
	c, err := resolveEndpoint(*home, *daemonURL, *token)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitDaemon
	}
	q := url.Values{}
	if *sessionID != "" {
		q.Set("session", *sessionID)
	} else if *workspace != "" {
		q.Set("workspace", *workspace)
	}
	var statuses []app.MCPServerStatus
	if err := c.doJSON(ctx, http.MethodGet, "/mcp/health?"+q.Encode(), nil, &statuses); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return mapErrExit(err)
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(statuses)
	} else {
		for _, s := range statuses {
			state := "ok"
			if !s.Enabled {
				state = "disabled"
			} else if !s.Healthy {
				state = "error: " + s.Error
			}
			fmt.Fprintf(stdout, "%-16s %-6s %-8s %s (%d tools)\n", s.Name, s.Transport, s.Source, state, len(s.Tools))
		}
	}
	for _, s := range statuses {
		if s.Enabled && !s.Healthy {
			return ExitFailed
		}
	}
	return ExitCompleted
}

func runExtensions(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("extensions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	workspace := fs.String("workspace", cwd, "Workspace directory")
	sessionID := fs.String("session", "", "Optional session ID")
	jsonOut := fs.Bool("json", false, "Output JSON")
	home := fs.String("home", "", "Override COBO_HOME directory")
	daemonURL := fs.String("url", "", "Direct cobod base URL")
	token := fs.String("token", "", "Direct cobod bearer token")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	c, err := resolveEndpoint(*home, *daemonURL, *token)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitDaemon
	}
	q := url.Values{}
	if *sessionID != "" {
		q.Set("session", *sessionID)
	} else if *workspace != "" {
		q.Set("workspace", *workspace)
	}
	var items []app.ExtensionInfo
	if err := c.doJSON(ctx, http.MethodGet, "/extensions?"+q.Encode(), nil, &items); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return mapErrExit(err)
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(items)
	} else {
		for _, item := range items {
			fmt.Fprintf(stdout, "%-16s %-8s tools=%d commands=%d hooks=%v\n", item.Name, item.Source, len(item.Tools), len(item.Commands), item.Hooks)
		}
	}
	return ExitCompleted
}
