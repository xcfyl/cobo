package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/daemonctl"
)

func runDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printDaemonUsage(stderr)
		return ExitUsage
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "status":
		fs := flag.NewFlagSet("daemon status", flag.ContinueOnError)
		fs.SetOutput(stderr)
		home := fs.String("home", "", "Override COBO_HOME directory")
		jsonOut := fs.Bool("json", false, "Print status as JSON")
		if err := fs.Parse(rest); err != nil {
			return ExitUsage
		}
		st := daemonctl.Inspect(ctx, *home, version)
		if *jsonOut {
			raw, _ := json.MarshalIndent(st, "", "  ")
			fmt.Fprintln(stdout, string(raw))
			if !st.Healthy {
				return ExitDaemon
			}
			return ExitCompleted
		}
		printDaemonStatus(stdout, st)
		if !st.Healthy {
			return ExitDaemon
		}
		return ExitCompleted

	case "start":
		fs := flag.NewFlagSet("daemon start", flag.ContinueOnError)
		fs.SetOutput(stderr)
		home := fs.String("home", "", "Override COBO_HOME directory")
		if err := fs.Parse(rest); err != nil {
			return ExitUsage
		}
		prev := daemonctl.Inspect(ctx, *home, version)
		if prev.Healthy {
			fmt.Fprintf(stdout, "cobod already running (pid %d, version %s, %s)\n", prev.Endpoint.PID, displayDaemonVersion(prev), prev.Endpoint.URL)
			if prev.Stale {
				fmt.Fprintf(stderr, "notice: running cobod is outdated (%s) — run `cobo daemon restart`\n", prev.StaleReason)
			}
			return ExitCompleted
		}
		if _, err := daemonctl.Start(ctx, *home, ""); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitDaemon
		}
		cur := daemonctl.Inspect(ctx, *home, version)
		fmt.Fprintf(stdout, "started cobod (pid %d, version %s, %s)\n", cur.Endpoint.PID, displayDaemonVersion(cur), cur.Endpoint.URL)
		return ExitCompleted

	case "stop":
		fs := flag.NewFlagSet("daemon stop", flag.ContinueOnError)
		fs.SetOutput(stderr)
		home := fs.String("home", "", "Override COBO_HOME directory")
		force := fs.Bool("force", false, "Force stop even if runs are active")
		if err := fs.Parse(rest); err != nil {
			return ExitUsage
		}
		res, err := daemonctl.Stop(ctx, *home, daemonctl.StopOptions{Force: *force})
		if err != nil {
			var activeErr *daemonctl.ActiveRunsError
			if errors.As(err, &activeErr) {
				fmt.Fprintln(stderr, "error:", activeErr.Error())
				return ExitFailed
			}
			fmt.Fprintln(stderr, "error:", err)
			return ExitDaemon
		}
		if !res.WasRunning {
			fmt.Fprintln(stdout, "cobod is not running")
			return ExitCompleted
		}
		fmt.Fprintf(stdout, "stopped cobod (pid %d, method %s)\n", res.Previous.Endpoint.PID, res.Method)
		return ExitCompleted

	case "restart":
		fs := flag.NewFlagSet("daemon restart", flag.ContinueOnError)
		fs.SetOutput(stderr)
		home := fs.String("home", "", "Override COBO_HOME directory")
		force := fs.Bool("force", false, "Force restart even if runs are active")
		if err := fs.Parse(rest); err != nil {
			return ExitUsage
		}
		rr, err := daemonctl.Restart(ctx, *home, version, daemonctl.StopOptions{Force: *force})
		if err != nil {
			var activeErr *daemonctl.ActiveRunsError
			if errors.As(err, &activeErr) {
				fmt.Fprintln(stderr, "error:", activeErr.Error())
				return ExitFailed
			}
			fmt.Fprintln(stderr, "error:", err)
			return ExitDaemon
		}
		note := ""
		if rr.RespawnedBySupervisor {
			note = " (respawned by service manager)"
		}
		if rr.Previous.Healthy {
			fmt.Fprintf(stdout, "restarted cobod: %s (pid %d) -> %s (pid %d)%s\n",
				displayDaemonVersion(rr.Previous), rr.Previous.Endpoint.PID,
				displayDaemonVersion(rr.Current), rr.Current.Endpoint.PID, note)
		} else {
			fmt.Fprintf(stdout, "started cobod: %s (pid %d, %s)%s\n",
				displayDaemonVersion(rr.Current), rr.Current.Endpoint.PID, rr.Current.Endpoint.URL, note)
		}
		return ExitCompleted

	case "logs":
		fs := flag.NewFlagSet("daemon logs", flag.ContinueOnError)
		fs.SetOutput(stderr)
		home := fs.String("home", "", "Override COBO_HOME directory")
		lines := fs.Int("n", 50, "Number of trailing log lines to show")
		follow := fs.Bool("f", false, "Follow new log output until interrupted")
		if err := fs.Parse(rest); err != nil {
			return ExitUsage
		}
		logPath, tail, err := daemonctl.TailLog(*home, *lines)
		if err != nil {
			if os.IsNotExist(err) {
				fmt.Fprintf(stderr, "no daemon log found at %s\n", logPath)
				return ExitCompleted
			}
			fmt.Fprintln(stderr, "error:", err)
			return ExitFailed
		}
		for _, line := range tail {
			fmt.Fprintln(stdout, line)
		}
		if !*follow {
			return ExitCompleted
		}
		if err := followLogFile(ctx, logPath, stdout); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(stderr, "error:", err)
			return ExitFailed
		}
		return ExitCompleted

	default:
		fmt.Fprintf(stderr, "unknown daemon subcommand %q\n\n", sub)
		printDaemonUsage(stderr)
		return ExitUsage
	}
}

func printDaemonUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  cobo daemon status [--home DIR] [--json]            Show cobod health, version, PID, and staleness
  cobo daemon start [--home DIR]                      Start cobod in the background if not running
  cobo daemon stop [--home DIR] [--force]             Gracefully stop cobod (protects active runs)
  cobo daemon restart [--home DIR] [--force]          Restart cobod onto the latest installed binary
  cobo daemon logs [--home DIR] [-n 50] [-f]          Inspect or follow cobod.log`)
}

func printDaemonStatus(w io.Writer, st daemonctl.Status) {
	if st.ProtocolMismatch != nil {
		fmt.Fprintf(w, "status:    running (protocol mismatch)\n")
		if st.Endpoint.Version != "" {
			fmt.Fprintf(w, "version:   %s\n", displayDaemonVersion(st))
		}
		if st.Endpoint.PID > 0 {
			fmt.Fprintf(w, "pid:       %d\n", st.Endpoint.PID)
		}
		if st.Endpoint.URL != "" {
			fmt.Fprintf(w, "endpoint:  %s\n", st.Endpoint.URL)
		}
		fmt.Fprintf(w, "data dir:  %s\n", st.DataDir)
		fmt.Fprintf(w, "log file:  %s\n", st.LogPath)
		if st.InstalledBinary != "" {
			fmt.Fprintf(w, "installed: %s\n", st.InstalledBinary)
		}
		fmt.Fprintf(w, "detail:    %s\n", st.ProtocolMismatch.Error())
		return
	}
	if !st.Healthy {
		fmt.Fprintf(w, "status:    stopped\n")
		fmt.Fprintf(w, "data dir:  %s\n", st.DataDir)
		fmt.Fprintf(w, "log file:  %s\n", st.LogPath)
		if st.InstalledBinary != "" {
			fmt.Fprintf(w, "installed: %s\n", st.InstalledBinary)
		}
		if st.Error != "" {
			fmt.Fprintf(w, "detail:    %s\n", st.Error)
		}
		return
	}
	state := "running (up-to-date)"
	if st.Stale {
		state = "running (outdated: " + st.StaleReason + ")"
	}
	fmt.Fprintf(w, "status:      %s\n", state)
	fmt.Fprintf(w, "version:     %s\n", displayDaemonVersion(st))
	if st.Endpoint.PID > 0 {
		fmt.Fprintf(w, "pid:         %d\n", st.Endpoint.PID)
	}
	if up := formatDaemonUptime(st.Endpoint.StartedAt); up != "" {
		fmt.Fprintf(w, "uptime:      %s\n", up)
	}
	fmt.Fprintf(w, "endpoint:    %s\n", st.Endpoint.URL)
	fmt.Fprintf(w, "active runs: %d\n", st.Health.ActiveRuns)
	if st.Endpoint.Binary != "" {
		fmt.Fprintf(w, "binary:      %s\n", st.Endpoint.Binary)
	}
	if st.InstalledBinary != "" && st.InstalledBinary != st.Endpoint.Binary {
		fmt.Fprintf(w, "installed:   %s\n", st.InstalledBinary)
	}
	fmt.Fprintf(w, "data dir:    %s\n", st.DataDir)
	fmt.Fprintf(w, "log file:    %s\n", st.LogPath)
}

func displayDaemonVersion(st daemonctl.Status) string {
	v := strings.TrimSpace(st.Endpoint.Version)
	if v == "" {
		return "legacy"
	}
	c := strings.TrimSpace(st.Endpoint.Commit)
	if c != "" && c != "none" {
		if len(c) > 7 {
			c = c[:7]
		}
		return v + " (" + c + ")"
	}
	return v
}

func formatDaemonUptime(startedAt string) string {
	ts, err := time.Parse(time.RFC3339, strings.TrimSpace(startedAt))
	if err != nil {
		return ""
	}
	d := time.Since(ts)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		days := int(d.Hours()) / 24
		hours := int(d.Hours()) % 24
		return fmt.Sprintf("%dd%dh", days, hours)
	}
}

func followLogFile(ctx context.Context, path string, out io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	offset, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	buf := make([]byte, 8192)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			if info.Size() < offset {
				offset = 0
				_, _ = f.Seek(0, io.SeekStart)
			}
			for {
				n, rerr := f.Read(buf)
				if n > 0 {
					offset += int64(n)
					_, _ = out.Write(buf[:n])
				}
				if rerr != nil {
					break
				}
			}
		}
	}
}
