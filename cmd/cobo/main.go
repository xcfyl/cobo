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
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/cobotui"
	"cobo.local/agent/internal/config"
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

type stringSliceFlag []string

func (f *stringSliceFlag) String() string { return strings.Join(*f, ",") }
func (f *stringSliceFlag) Set(v string) error {
	v = strings.TrimSpace(v)
	if v != "" {
		*f = append(*f, v)
	}
	return nil
}

func (c client) healthy(timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return c.doJSON(ctx, http.MethodGet, "/health", nil, nil) == nil
}

func readEndpointFile(dir string) (client, error) {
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

func shouldAutoStart(dir string, noAutoStart bool) bool {
	if noAutoStart {
		return false
	}
	if cfg, ok, err := config.ReadFile(config.GlobalPath(dir)); err == nil && ok && cfg.AutoStartDaemon != nil {
		return *cfg.AutoStartDaemon
	}
	return true
}

func findCobodBinary() (string, bool) {
	if exe, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(exe), "cobod")
		if info, err := os.Stat(sibling); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return sibling, true
		}
	}
	if p, err := exec.LookPath("cobod"); err == nil {
		return p, true
	}
	return "", false
}

func ensureDaemonStarted(homeDir string, noAutoStart bool) (client, error) {
	dir, err := config.HomeDir(homeDir)
	if err != nil {
		return client{}, err
	}
	if c, err := readEndpointFile(dir); err == nil && c.healthy(400*time.Millisecond) {
		return c, nil
	}
	if !shouldAutoStart(dir, noAutoStart) {
		return readEndpointFile(dir)
	}
	bin, ok := findCobodBinary()
	if !ok {
		return readEndpointFile(dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return client{}, err
	}
	logFile, err := os.OpenFile(filepath.Join(dir, "cobod.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return client{}, err
	}
	cmd := exec.Command(bin, "-data", dir)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		return client{}, fmt.Errorf("auto-start cobod: %w", startErr)
	}
	_ = cmd.Process.Release()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := readEndpointFile(dir); err == nil && c.healthy(300*time.Millisecond) {
			return c, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return client{}, fmt.Errorf("auto-started cobod (%s) did not become healthy within 3s (see %s/cobod.log)", bin, dir)
}

func resolveEndpoint(homeDir, rawURL, rawToken string) (client, error) {
	return resolveEndpointOpts(homeDir, rawURL, rawToken, true)
}

func resolveEndpointOpts(homeDir, rawURL, rawToken string, noAutoStart bool) (client, error) {
	if strings.TrimSpace(rawURL) != "" {
		return client{
			baseURL: strings.TrimRight(strings.TrimSpace(rawURL), "/"),
			token:   strings.TrimSpace(rawToken),
			http:    &http.Client{},
		}, nil
	}
	if !noAutoStart {
		return ensureDaemonStarted(homeDir, false)
	}
	dir, err := config.HomeDir(homeDir)
	if err != nil {
		return client{}, err
	}
	return readEndpointFile(dir)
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
	case "config":
		return runConfig(args[1:], stdout, stderr)
	case "reload":
		return runReload(ctx, args[1:], stdout, stderr)
	case "trigger", "triggers":
		return runTrigger(ctx, args[1:], stdout, stderr)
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
	noAutoStart := fs.Bool("no-autostart", false, "Do not automatically launch cobod if unreachable")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q (use `cobo exec` for headless prompts)\n", fs.Arg(0))
		return ExitUsage
	}
	if strings.TrimSpace(*daemonURL) == "" && !*noAutoStart {
		_, _ = ensureDaemonStarted(*home, false)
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
  cobo run --session ID|last "<p>"     Continue an existing (or latest) session headlessly
  cobo mcp health [flags]              Check health of global + project MCP servers
  cobo extensions [flags]              List discovered global + project extensions
  cobo config <subcommand> [flags]     Inspect, edit, or validate ~/.cobo/config.json and .cobo/config.json
  cobo reload [flags]                  Hot-reload config, skills, extensions, roles, and idle MCP sessions
  cobo trigger <subcommand> [flags]    Manage zero-token preflight scheduled triggers (list|add|run|enable|disable|delete)

Headless exec/run highlights:
  --trust                 Trust workspace .cobo/ config, MCP servers, and extensions
  --auto-approve          Auto-approve policy prompts (skips ask_user with assumption note)
  --output-schema FILE    Require valid JSON output matching JSON Schema file
  --max-budget-usd FLOAT  Cancel run if estimated USD cost exceeds cap
  --image PATH            Attach local PNG/JPEG/WebP/GIF image (repeatable)
  --no-autostart          Disable automatic cobod launch when unreachable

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
	trustWS := fs.Bool("trust", false, "Trust the target workspace's .cobo/ configuration, MCP servers, and extensions before running")
	outputSchema := fs.String("output-schema", "", "Path to a JSON Schema file; instructs model to return JSON and validates final reply is valid JSON")
	maxBudgetUSD := fs.Float64("max-budget-usd", 0, "Cancel the run if estimated USD cost exceeds this cap")
	noAutoStart := fs.Bool("no-autostart", false, "Do not automatically start cobod when endpoint.json is missing/unreachable")
	var imagePaths stringSliceFlag
	fs.Var(&imagePaths, "image", "Attach a local image file (PNG/JPEG/WebP/GIF); repeatable")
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
	requireJSON := false
	if strings.TrimSpace(*outputSchema) != "" {
		rawSchema, sErr := os.ReadFile(*outputSchema)
		if sErr != nil {
			fmt.Fprintln(stderr, "error reading --output-schema:", sErr)
			return ExitUsage
		}
		if !json.Valid(rawSchema) {
			fmt.Fprintln(stderr, "error: --output-schema file is not valid JSON")
			return ExitUsage
		}
		prompt += "\n\nRespond with ONLY valid JSON conforming to the following JSON Schema (no markdown fences or surrounding prose):\n" + strings.TrimSpace(string(rawSchema))
		requireJSON = true
	}
	var attachments []app.AttachmentInput
	for _, img := range imagePaths {
		att, _, aErr := cobotui.LoadImageAttachment(*workspace, img)
		if aErr != nil {
			fmt.Fprintln(stderr, "error loading --image:", aErr)
			return ExitUsage
		}
		attachments = append(attachments, att)
	}

	c, err := resolveEndpointOpts(*home, *daemonURL, *token, *noAutoStart)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitDaemon
	}

	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	if *trustWS {
		if err := c.doJSON(runCtx, http.MethodPut, "/workspaces/trust", map[string]any{
			"workspace": *workspace,
			"trusted":   true,
		}, nil); err != nil {
			fmt.Fprintln(stderr, "error trusting workspace:", err)
			return mapErrExit(err)
		}
	}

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

	payload := map[string]any{
		"submissionId": "cli-" + agent.ID(),
		"input":        prompt,
	}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	var run app.Run
	if err := c.doJSON(runCtx, http.MethodPost, "/sessions/"+sess.ID+"/runs", payload, &run); err != nil {
		fmt.Fprintln(stderr, "error submitting run:", err)
		return mapErrExit(err)
	}

	return watchRun(runCtx, c, sess.ID, run.ID, 0, watchOptions{
		jsonOut:      *jsonOut,
		autoApprove:  *autoApprove,
		requireJSON:  requireJSON,
		maxBudgetUSD: *maxBudgetUSD,
	}, stdout, stderr)
}

func runExisting(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	workspace := fs.String("workspace", cwd, "Workspace directory (used with --session last)")
	fs.StringVar(workspace, "C", cwd, "Workspace directory (shorthand)")
	sessionID := fs.String("session", "", "Existing session ID (or 'last' for most recent session)")
	fs.StringVar(sessionID, "s", "", "Existing session ID (shorthand)")
	steer := fs.Bool("steer", false, "Send as steering input if a run is already active")
	followup := fs.Bool("followup", false, "Send as follow-up input if a run is already active")
	jsonOut := fs.Bool("json", false, "Stream structured JSONL events and final summary to stdout")
	autoApprove := fs.Bool("auto-approve", false, "Automatically approve policy prompts")
	trustWS := fs.Bool("trust", false, "Trust the session workspace's .cobo/ configuration before running")
	outputSchema := fs.String("output-schema", "", "Path to a JSON Schema file; validates final reply is valid JSON")
	maxBudgetUSD := fs.Float64("max-budget-usd", 0, "Cancel the run if estimated USD cost exceeds this cap")
	noAutoStart := fs.Bool("no-autostart", false, "Do not automatically start cobod when unreachable")
	var imagePaths stringSliceFlag
	fs.Var(&imagePaths, "image", "Attach a local image file (PNG/JPEG/WebP/GIF); repeatable")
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
	requireJSON := false
	if strings.TrimSpace(*outputSchema) != "" {
		rawSchema, sErr := os.ReadFile(*outputSchema)
		if sErr != nil {
			fmt.Fprintln(stderr, "error reading --output-schema:", sErr)
			return ExitUsage
		}
		if !json.Valid(rawSchema) {
			fmt.Fprintln(stderr, "error: --output-schema file is not valid JSON")
			return ExitUsage
		}
		prompt += "\n\nRespond with ONLY valid JSON conforming to the following JSON Schema (no markdown fences or surrounding prose):\n" + strings.TrimSpace(string(rawSchema))
		requireJSON = true
	}

	c, err := resolveEndpointOpts(*home, *daemonURL, *token, *noAutoStart)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitDaemon
	}

	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	sid := strings.TrimSpace(*sessionID)
	if sid == "last" {
		var list []app.Session
		if err := c.doJSON(runCtx, http.MethodGet, "/sessions?archived=false", nil, &list); err != nil {
			fmt.Fprintln(stderr, "error listing sessions:", err)
			return mapErrExit(err)
		}
		wantWS, _ := filepath.Abs(*workspace)
		if resolved, rErr := filepath.EvalSymlinks(wantWS); rErr == nil {
			wantWS = resolved
		}
		picked := ""
		for _, item := range list {
			itemWS := item.Workspace
			if resolved, rErr := filepath.EvalSymlinks(itemWS); rErr == nil {
				itemWS = resolved
			}
			if itemWS == wantWS {
				picked = item.ID
				break
			}
		}
		if picked == "" && len(list) > 0 {
			picked = list[0].ID
		}
		if picked == "" {
			fmt.Fprintln(stderr, "error: no existing session found for --session last")
			return ExitFailed
		}
		sid = picked
	}

	var snap app.Snapshot
	if err := c.doJSON(runCtx, http.MethodGet, "/sessions/"+sid, nil, &snap); err != nil {
		fmt.Fprintln(stderr, "error loading session:", err)
		return mapErrExit(err)
	}
	var attachments []app.AttachmentInput
	for _, img := range imagePaths {
		att, _, aErr := cobotui.LoadImageAttachment(snap.Session.Workspace, img)
		if aErr != nil {
			fmt.Fprintln(stderr, "error loading --image:", aErr)
			return ExitUsage
		}
		attachments = append(attachments, att)
	}
	if *trustWS {
		if err := c.doJSON(runCtx, http.MethodPut, "/workspaces/trust", map[string]any{
			"workspace": snap.Session.Workspace,
			"trusted":   true,
		}, nil); err != nil {
			fmt.Fprintln(stderr, "error trusting workspace:", err)
			return mapErrExit(err)
		}
	}

	var runID string
	if len(snap.Runs) > 0 {
		last := snap.Runs[len(snap.Runs)-1]
		if (last.State == "queued" || last.State == "running" || last.State == "waiting") && (*steer || *followup) {
			kind := "followup"
			if *steer {
				kind = "steering"
			}
			payload := map[string]any{
				"submissionId": "cli-" + agent.ID(),
				"input":        prompt,
				"kind":         kind,
			}
			if len(attachments) > 0 {
				payload["attachments"] = attachments
			}
			if err := c.doJSON(runCtx, http.MethodPost, "/runs/"+last.ID+"/inputs", payload, nil); err != nil {
				fmt.Fprintln(stderr, "error sending input:", err)
				return mapErrExit(err)
			}
			runID = last.ID
		}
	}
	if runID == "" {
		payload := map[string]any{
			"submissionId": "cli-" + agent.ID(),
			"input":        prompt,
		}
		if len(attachments) > 0 {
			payload["attachments"] = attachments
		}
		var run app.Run
		if err := c.doJSON(runCtx, http.MethodPost, "/sessions/"+sid+"/runs", payload, &run); err != nil {
			fmt.Fprintln(stderr, "error submitting run:", err)
			return mapErrExit(err)
		}
		runID = run.ID
	}

	return watchRun(runCtx, c, sid, runID, snap.After, watchOptions{
		jsonOut:      *jsonOut,
		autoApprove:  *autoApprove,
		requireJSON:  requireJSON,
		maxBudgetUSD: *maxBudgetUSD,
	}, stdout, stderr)
}

type watchOptions struct {
	jsonOut      bool
	autoApprove  bool
	requireJSON  bool
	maxBudgetUSD float64
}

func watchRun(ctx context.Context, c client, sessionID, runID string, after int64, opts watchOptions, stdout, stderr io.Writer) int {
	jsonOut, autoApprove := opts.jsonOut, opts.autoApprove
	budgetExceeded := false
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
				if opts.maxBudgetUSD > 0 && !budgetExceeded && u.EstimatedCostUSD > opts.maxBudgetUSD {
					budgetExceeded = true
					cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
					_ = c.doJSON(cctx, http.MethodPost, "/runs/"+runID+"/cancel", nil, nil)
					ccancel()
					if !jsonOut {
						fmt.Fprintf(stderr, "[budget] estimated cost $%.4f exceeded --max-budget-usd $%.4f; cancelling run\n", u.EstimatedCostUSD, opts.maxBudgetUSD)
					}
				}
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
				isQuestion := appr.Kind == "question" || appr.Tool == "ask_user"
				if autoApprove {
					ans := app.ApprovalAnswer{
						Approve: true,
						Scope:   "allow_once",
						Note:    "auto-approved by cobo headless CLI",
					}
					if isQuestion {
						ans = app.ApprovalAnswer{
							Approve: false,
							Scope:   "deny",
							Note:    "non-interactive mode: proceed with your best reasonable assumption and state it explicitly",
						}
					}
					if err := c.doJSON(ctx, http.MethodPost, "/approvals/"+appr.ID, ans, nil); err != nil && !jsonOut {
						fmt.Fprintf(stderr, "[approval] auto-response failed: %v\n", err)
					}
				} else if !jsonOut {
					if isQuestion {
						fmt.Fprintf(stderr, "[question required] %s\n", appr.Reason)
					} else {
						fmt.Fprintf(stderr, "[approval required] tool=%s reason=%s\n", appr.Tool, appr.Reason)
					}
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
			if opts.requireJSON && !json.Valid([]byte(strings.TrimSpace(lastText))) {
				return true, finish(ExitFailed, "completed", "final response is not valid JSON matching --output-schema")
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
			if budgetExceeded && finalError == "" {
				finalError = fmt.Sprintf("exceeded --max-budget-usd ($%.4f)", opts.maxBudgetUSD)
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
