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
	"strings"

	"github.com/xcfyl/cobo/internal/app"
)

func runReload(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reload", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	workspace := fs.String("workspace", cwd, "Workspace directory")
	fs.StringVar(workspace, "C", cwd, "Workspace directory (shorthand)")
	sessionID := fs.String("session", "", "Optional session ID")
	jsonOut := fs.Bool("json", false, "Print JSON output")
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
	var res app.ReloadResult
	if err := c.doJSON(ctx, http.MethodPost, "/reload", map[string]string{
		"workspace": *workspace,
		"sessionId": *sessionID,
	}, &res); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return mapErrExit(err)
	}
	if *jsonOut {
		_ = json.NewEncoder(stdout).Encode(res)
		return ExitCompleted
	}
	fmt.Fprintf(stdout, "reloaded workspace=%s trusted=%v workers=%d skills=%d extensions=%d agents=%d mcp=%d triggers=%d\n",
		res.Workspace, res.Trusted, res.Workers, res.Skills, res.Extensions, res.CustomAgents, res.MCPServers, res.Triggers)
	return ExitCompleted
}

func runTrigger(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stderr, "Usage: cobo trigger <list|add|run|enable|disable|delete> [flags]")
		return ExitUsage
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list", "ls":
		fs := flag.NewFlagSet("trigger list", flag.ContinueOnError)
		fs.SetOutput(stderr)
		jsonOut := fs.Bool("json", false, "Print JSON output")
		home := fs.String("home", "", "Override COBO_HOME directory")
		daemonURL := fs.String("url", "", "Direct cobod base URL")
		token := fs.String("token", "", "Direct cobod bearer token")
		if err := fs.Parse(rest); err != nil {
			return ExitUsage
		}
		c, err := resolveEndpoint(*home, *daemonURL, *token)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitDaemon
		}
		var items []app.Trigger
		if err := c.doJSON(ctx, http.MethodGet, "/triggers", nil, &items); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return mapErrExit(err)
		}
		if *jsonOut {
			_ = json.NewEncoder(stdout).Encode(items)
			return ExitCompleted
		}
		if len(items) == 0 {
			fmt.Fprintln(stdout, "no triggers configured")
			return ExitCompleted
		}
		for _, tr := range items {
			state := "on"
			if !tr.Enabled {
				state = "off"
			}
			fmt.Fprintf(stdout, "%s  [%s]  %s  (%s)  fired=%d skipped=%d last=%s\n",
				tr.ID, state, tr.Name, tr.Schedule, tr.FireCount, tr.SkipCount, tr.LastStatus)
		}
		return ExitCompleted

	case "add", "create":
		fs := flag.NewFlagSet("trigger add", flag.ContinueOnError)
		fs.SetOutput(stderr)
		cwd, _ := os.Getwd()
		name := fs.String("name", "", "Trigger name (required)")
		workspace := fs.String("workspace", cwd, "Workspace directory")
		fs.StringVar(workspace, "C", cwd, "Workspace directory (shorthand)")
		schedule := fs.String("schedule", "", "Cron expression (e.g. '*/10 * * * *') or '@every 5m'")
		preflight := fs.String("preflight", "", "Zero-token local preflight shell command; empty stdout / exit 1 skips LLM")
		prompt := fs.String("prompt", "", "Prompt sent to agent when triggered (supports {{output}})")
		mode := fs.String("mode", "workspace-write", "Execution mode (read-only, workspace-write, full-access)")
		profileID := fs.String("model", "", "Optional model profile ID")
		sessionID := fs.String("session", "", "Optional existing session ID to reuse")
		jsonOut := fs.Bool("json", false, "Print JSON output")
		home := fs.String("home", "", "Override COBO_HOME directory")
		daemonURL := fs.String("url", "", "Direct cobod base URL")
		token := fs.String("token", "", "Direct cobod bearer token")
		if err := fs.Parse(rest); err != nil {
			return ExitUsage
		}
		c, err := resolveEndpoint(*home, *daemonURL, *token)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitDaemon
		}
		var created app.Trigger
		if err := c.doJSON(ctx, http.MethodPost, "/triggers", app.TriggerInput{
			Name:         *name,
			Workspace:    *workspace,
			SessionID:    *sessionID,
			ProfileID:    *profileID,
			Mode:         *mode,
			Schedule:     *schedule,
			PreflightCmd: *preflight,
			Prompt:       *prompt,
		}, &created); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return mapErrExit(err)
		}
		if *jsonOut {
			_ = json.NewEncoder(stdout).Encode(created)
			return ExitCompleted
		}
		fmt.Fprintf(stdout, "created trigger %s (%s, next=%s)\n", created.ID, created.Name, created.NextRun)
		return ExitCompleted

	case "run":
		fs := flag.NewFlagSet("trigger run", flag.ContinueOnError)
		fs.SetOutput(stderr)
		jsonOut := fs.Bool("json", false, "Print JSON output")
		home := fs.String("home", "", "Override COBO_HOME directory")
		daemonURL := fs.String("url", "", "Direct cobod base URL")
		token := fs.String("token", "", "Direct cobod bearer token")
		if err := fs.Parse(rest); err != nil || fs.NArg() != 1 {
			fmt.Fprintln(stderr, "Usage: cobo trigger run [flags] <trigger-id>")
			return ExitUsage
		}
		c, err := resolveEndpoint(*home, *daemonURL, *token)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitDaemon
		}
		var res app.TriggerRunResult
		if err := c.doJSON(ctx, http.MethodPost, "/triggers/"+url.PathEscape(strings.TrimSpace(fs.Arg(0)))+"/run", nil, &res); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return mapErrExit(err)
		}
		if *jsonOut {
			_ = json.NewEncoder(stdout).Encode(res)
			return ExitCompleted
		}
		fmt.Fprintf(stdout, "status=%s session=%s run=%s", res.Status, res.SessionID, res.RunID)
		if res.Error != "" {
			fmt.Fprintf(stdout, " error=%s", res.Error)
		}
		fmt.Fprintln(stdout)
		return ExitCompleted

	case "enable", "disable":
		fs := flag.NewFlagSet("trigger "+sub, flag.ContinueOnError)
		fs.SetOutput(stderr)
		home := fs.String("home", "", "Override COBO_HOME directory")
		daemonURL := fs.String("url", "", "Direct cobod base URL")
		token := fs.String("token", "", "Direct cobod bearer token")
		if err := fs.Parse(rest); err != nil || fs.NArg() != 1 {
			fmt.Fprintf(stderr, "Usage: cobo trigger %s [flags] <trigger-id>\n", sub)
			return ExitUsage
		}
		c, err := resolveEndpoint(*home, *daemonURL, *token)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitDaemon
		}
		var tr app.Trigger
		if err := c.doJSON(ctx, http.MethodPost, "/triggers/"+url.PathEscape(fs.Arg(0))+"/toggle",
			map[string]bool{"enabled": sub == "enable"}, &tr); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return mapErrExit(err)
		}
		fmt.Fprintf(stdout, "%s enabled=%v next=%s\n", tr.ID, tr.Enabled, tr.NextRun)
		return ExitCompleted

	case "delete", "rm":
		fs := flag.NewFlagSet("trigger delete", flag.ContinueOnError)
		fs.SetOutput(stderr)
		home := fs.String("home", "", "Override COBO_HOME directory")
		daemonURL := fs.String("url", "", "Direct cobod base URL")
		token := fs.String("token", "", "Direct cobod bearer token")
		if err := fs.Parse(rest); err != nil || fs.NArg() != 1 {
			fmt.Fprintln(stderr, "Usage: cobo trigger delete [flags] <trigger-id>")
			return ExitUsage
		}
		c, err := resolveEndpoint(*home, *daemonURL, *token)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitDaemon
		}
		if err := c.doJSON(ctx, http.MethodDelete, "/triggers/"+url.PathEscape(fs.Arg(0)), nil, nil); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return mapErrExit(err)
		}
		fmt.Fprintf(stdout, "deleted %s\n", fs.Arg(0))
		return ExitCompleted

	default:
		fmt.Fprintf(stderr, "unknown trigger subcommand %q\n", sub)
		return ExitUsage
	}
}
