package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/app"
)

func openBrowserURL(raw string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", raw)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", raw)
	default:
		cmd = exec.Command("xdg-open", raw)
	}
	return cmd.Start()
}

func runMCPCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printMCPUsage(stderr)
		return ExitUsage
	}
	switch args[0] {
	case "health":
		return runMCPHealth(ctx, args[1:], stdout, stderr)
	case "login":
		return runMCPLogin(ctx, args[1:], stdout, stderr)
	case "logout":
		return runMCPLogout(ctx, args[1:], stdout, stderr)
	case "resources":
		return runMCPResources(ctx, args[1:], stdout, stderr)
	case "prompts":
		return runMCPPrompts(ctx, args[1:], stdout, stderr)
	default:
		printMCPUsage(stderr)
		return ExitUsage
	}
}

func printMCPUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: cobo mcp <health|login|logout|resources|prompts> [flags]")
	fmt.Fprintln(w, "  cobo mcp health [--workspace DIR] [--session ID] [--json]")
	fmt.Fprintln(w, "  cobo mcp login <name> [--workspace DIR] [--session ID] [--no-browser]")
	fmt.Fprintln(w, "  cobo mcp logout <name> [--workspace DIR] [--session ID]")
	fmt.Fprintln(w, "  cobo mcp resources [--workspace DIR] [--session ID] [--server NAME] [--json]")
	fmt.Fprintln(w, "  cobo mcp prompts [--workspace DIR] [--session ID] [--server NAME] [--json]")
}

func runMCPHealth(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp health", flag.ContinueOnError)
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
			extra := fmt.Sprintf("%d tools", len(s.Tools))
			if s.ResourceCount > 0 {
				extra += fmt.Sprintf(", %d resources", s.ResourceCount)
			}
			if s.PromptCount > 0 {
				extra += fmt.Sprintf(", %d prompts", s.PromptCount)
			}
			fmt.Fprintf(stdout, "%-16s %-6s %-8s %s (%s)\n", s.Name, s.Transport, s.Source, state, extra)
		}
	}
	for _, s := range statuses {
		if s.Enabled && !s.Healthy {
			return ExitFailed
		}
	}
	return ExitCompleted
}

func runMCPLogin(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	workspace := fs.String("workspace", cwd, "Workspace directory")
	sessionID := fs.String("session", "", "Optional session ID")
	noBrowser := fs.Bool("no-browser", false, "Print authorization URL without launching a browser")
	home := fs.String("home", "", "Override COBO_HOME directory")
	daemonURL := fs.String("url", "", "Direct cobod base URL")
	token := fs.String("token", "", "Direct cobod bearer token")
	var name string
	var flagArgs []string
	for _, a := range args {
		if name == "" && !strings.HasPrefix(a, "-") {
			name = a
		} else {
			flagArgs = append(flagArgs, a)
		}
	}
	if err := fs.Parse(flagArgs); err != nil {
		return ExitUsage
	}
	if name == "" && fs.NArg() > 0 {
		name = fs.Arg(0)
	}
	if strings.TrimSpace(name) == "" {
		fmt.Fprintln(stderr, "usage: cobo mcp login <name> [--workspace DIR] [--session ID] [--no-browser]")
		return ExitUsage
	}
	c, err := resolveEndpoint(*home, *daemonURL, *token)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitDaemon
	}
	var started app.MCPOAuthStart
	route := "/mcp/servers/" + url.PathEscape(name) + "/oauth/start"
	if err := c.doJSON(ctx, http.MethodPost, route, map[string]string{
		"workspace": *workspace,
		"sessionId": *sessionID,
	}, &started); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return mapErrExit(err)
	}
	if !*noBrowser {
		if bErr := openBrowserURL(started.AuthURL); bErr != nil {
			fmt.Fprintf(stderr, "could not open browser automatically (%v)\n", bErr)
		}
	}
	fmt.Fprintf(stdout, "Authorize %s in your browser:\n  %s\nWaiting for callback on %s ...\n", started.Server, started.AuthURL, started.RedirectURI)

	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var status app.MCPOAuthStatus
	waitRoute := "/mcp/servers/" + url.PathEscape(name) + "/oauth/wait"
	if err := c.doJSON(waitCtx, http.MethodPost, waitRoute, map[string]string{"state": started.State}, &status); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return mapErrExit(err)
	}
	if status.Status != "completed" {
		fmt.Fprintf(stderr, "oauth %s: %s\n", status.Status, status.Error)
		return ExitFailed
	}
	fmt.Fprintf(stdout, "Authenticated MCP server %q.\n", name)
	return ExitCompleted
}

func runMCPLogout(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp logout", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	workspace := fs.String("workspace", cwd, "Workspace directory")
	sessionID := fs.String("session", "", "Optional session ID")
	home := fs.String("home", "", "Override COBO_HOME directory")
	daemonURL := fs.String("url", "", "Direct cobod base URL")
	token := fs.String("token", "", "Direct cobod bearer token")
	var name string
	var flagArgs []string
	for _, a := range args {
		if name == "" && !strings.HasPrefix(a, "-") {
			name = a
		} else {
			flagArgs = append(flagArgs, a)
		}
	}
	if err := fs.Parse(flagArgs); err != nil {
		return ExitUsage
	}
	if name == "" && fs.NArg() > 0 {
		name = fs.Arg(0)
	}
	if strings.TrimSpace(name) == "" {
		fmt.Fprintln(stderr, "usage: cobo mcp logout <name> [--workspace DIR] [--session ID]")
		return ExitUsage
	}
	c, err := resolveEndpoint(*home, *daemonURL, *token)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitDaemon
	}
	route := "/mcp/servers/" + url.PathEscape(name) + "/oauth/logout"
	if err := c.doJSON(ctx, http.MethodPost, route, map[string]string{
		"workspace": *workspace,
		"sessionId": *sessionID,
	}, nil); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return mapErrExit(err)
	}
	fmt.Fprintf(stdout, "Cleared stored OAuth token for MCP server %q.\n", name)
	return ExitCompleted
}

func runMCPResources(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp resources", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	workspace := fs.String("workspace", cwd, "Workspace directory")
	sessionID := fs.String("session", "", "Optional session ID")
	server := fs.String("server", "", "Optional MCP server filter")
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
	if *server != "" {
		q.Set("server", *server)
	}
	var list app.MCPResourceList
	if err := c.doJSON(ctx, http.MethodGet, "/mcp/resources?"+q.Encode(), nil, &list); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return mapErrExit(err)
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(list)
		return ExitCompleted
	}
	for _, r := range list.Resources {
		fmt.Fprintf(stdout, "%-16s %s  %s\n", r.Server, r.URI, r.Description)
	}
	for _, rt := range list.Templates {
		fmt.Fprintf(stdout, "%-16s template:%s  %s\n", rt.Server, rt.URITemplate, rt.Description)
	}
	for _, w := range list.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	return ExitCompleted
}

func runMCPPrompts(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp prompts", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	workspace := fs.String("workspace", cwd, "Workspace directory")
	sessionID := fs.String("session", "", "Optional session ID")
	server := fs.String("server", "", "Optional MCP server filter")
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
	if *server != "" {
		q.Set("server", *server)
	}
	var list app.MCPPromptList
	if err := c.doJSON(ctx, http.MethodGet, "/mcp/prompts?"+q.Encode(), nil, &list); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return mapErrExit(err)
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(list)
		return ExitCompleted
	}
	for _, p := range list.Prompts {
		fmt.Fprintf(stdout, "/mcp:%s:%s  %s\n", p.Server, p.Name, p.Description)
	}
	for _, w := range list.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	return ExitCompleted
}
