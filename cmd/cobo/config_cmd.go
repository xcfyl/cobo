package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/internal/daemonctl"
)

func runConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printConfigUsage(stderr)
		return ExitUsage
	}
	sub := args[0]
	rest := args[1:]
	fs := flag.NewFlagSet("config "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	home := fs.String("home", "", "Override COBO_HOME directory (default ~/.cobo)")
	workspace := fs.String("workspace", cwd, "Workspace directory for project/local config resolution")
	fs.StringVar(workspace, "C", cwd, "Workspace directory (shorthand)")
	scope := fs.String("scope", "global", "Target scope for set/edit/path: global, project, or local")
	trusted := fs.Bool("trust", false, "Include privileged project config fields when inspecting")
	jsonOut := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(rest); err != nil {
		return ExitUsage
	}

	homeDir, err := config.HomeDir(*home)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return ExitFailed
	}

	targetPath := func(sc string) (string, os.FileMode, error) {
		switch strings.ToLower(strings.TrimSpace(sc)) {
		case "", "global":
			return config.GlobalPath(homeDir), 0o600, nil
		case "project":
			return config.ProjectPath(*workspace), 0o644, nil
		case "local":
			return config.LocalPath(*workspace), 0o600, nil
		default:
			return "", 0, fmt.Errorf("invalid scope %q (want global, project, or local)", sc)
		}
	}

	switch sub {
	case "path":
		p, _, err := targetPath(*scope)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitUsage
		}
		if *jsonOut {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(config.Paths{
				Home:    homeDir,
				Global:  config.GlobalPath(homeDir),
				Project: config.ProjectPath(*workspace),
				Local:   config.LocalPath(*workspace),
			})
			return ExitCompleted
		}
		fmt.Fprintln(stdout, p)
		return ExitCompleted

	case "list":
		res, err := config.Load(config.LoadOptions{
			HomeDir:      homeDir,
			Workspace:    *workspace,
			TrustProject: *trusted,
		})
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitFailed
		}
		if *jsonOut {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(res)
			return ExitCompleted
		}
		fmt.Fprintf(stdout, "home:    %s\nglobal:  %s\nproject: %s\nlocal:   %s\n\n",
			res.Paths.Home, res.Paths.Global, res.Paths.Project, res.Paths.Local)
		keys := make([]string, 0, len(res.Sources))
		for k := range res.Sources {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			val, ok, _ := config.Get(res.Effective, k)
			if !ok {
				continue
			}
			raw, _ := json.Marshal(val)
			fmt.Fprintf(stdout, "%-28s %-9s %s\n", k, "["+res.Sources[k]+"]", string(raw))
		}
		if len(res.IgnoredUntrusted) > 0 {
			fmt.Fprintf(stdout, "\nignored (untrusted project): %s\n", strings.Join(res.IgnoredUntrusted, ", "))
		}
		return ExitCompleted

	case "get":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "usage: cobo config get [flags] <dot.key>")
			return ExitUsage
		}
		key := fs.Arg(0)
		res, err := config.Load(config.LoadOptions{
			HomeDir:      homeDir,
			Workspace:    *workspace,
			TrustProject: *trusted,
		})
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitFailed
		}
		val, found, err := config.Get(res.Effective, key)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitFailed
		}
		if !found {
			fmt.Fprintf(stderr, "config key %q is not set\n", key)
			return ExitFailed
		}
		if s, ok := val.(string); ok && !*jsonOut {
			fmt.Fprintln(stdout, s)
			return ExitCompleted
		}
		raw, _ := json.MarshalIndent(val, "", "  ")
		fmt.Fprintln(stdout, string(raw))
		return ExitCompleted

	case "set":
		if fs.NArg() != 2 {
			fmt.Fprintln(stderr, "usage: cobo config set [flags] <dot.key> <value>")
			return ExitUsage
		}
		p, perm, err := targetPath(*scope)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitUsage
		}
		key, rawVal := fs.Arg(0), fs.Arg(1)
		// Single Write Authority: when cobod is running for this COBO_HOME, route the
		// write through cobod's serialized PATCH /v1/config endpoint instead of racing on disk.
		if st := daemonctl.Inspect(context.Background(), homeDir, version); st.Healthy {
			var parsed any = rawVal
			if spec, ok := config.LookupSpec(key); ok {
				v, perr := config.ParseSettingInput(spec, rawVal)
				if perr != nil {
					fmt.Fprintln(stderr, "error:", perr)
					return ExitFailed
				}
				parsed = v
			} else {
				// Let SetInFile's scalar parsing semantics apply via a quick fallback if unknown to catalog.
				var v any
				if json.Unmarshal([]byte(rawVal), &v) == nil {
					parsed = v
				}
			}
			cli := client{baseURL: st.Endpoint.URL, token: st.Endpoint.Token, http: &http.Client{}}
			reqCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := cli.doJSON(reqCtx, http.MethodPatch, "/config", map[string]any{
				"scope":     strings.ToLower(strings.TrimSpace(*scope)),
				"workspace": *workspace,
				"patch":     map[string]any{key: parsed},
			}, nil)
			cancel()
			if err != nil {
				fmt.Fprintln(stderr, "error:", err)
				return ExitFailed
			}
			fmt.Fprintf(stdout, "updated %s (%s)\n", key, p)
			return ExitCompleted
		}
		if _, err := config.SetInFile(p, key, rawVal, perm); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitFailed
		}
		fmt.Fprintf(stdout, "updated %s (%s)\n", key, p)
		return ExitCompleted

	case "validate":
		checked := 0
		failed := false
		for _, item := range []struct{ label, path string }{
			{"global", config.GlobalPath(homeDir)},
			{"project", config.ProjectPath(*workspace)},
			{"local", config.LocalPath(*workspace)},
		} {
			if item.path == "" {
				continue
			}
			_, ok, err := config.ReadFile(item.path)
			if !ok {
				continue
			}
			checked++
			if err != nil {
				fmt.Fprintf(stderr, "FAIL %-8s %s: %v\n", item.label, item.path, err)
				failed = true
			} else {
				fmt.Fprintf(stdout, "OK   %-8s %s\n", item.label, item.path)
			}
		}
		if checked == 0 {
			fmt.Fprintf(stdout, "no config.json files found (global path: %s)\n", config.GlobalPath(homeDir))
		}
		if failed {
			return ExitFailed
		}
		return ExitCompleted

	case "edit":
		p, perm, err := targetPath(*scope)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitUsage
		}
		if _, err := os.Stat(p); os.IsNotExist(err) {
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				fmt.Fprintln(stderr, "error:", err)
				return ExitFailed
			}
			if err := os.WriteFile(p, []byte("{\n}\n"), perm); err != nil {
				fmt.Fprintln(stderr, "error:", err)
				return ExitFailed
			}
		}
		editor := strings.TrimSpace(os.Getenv("VISUAL"))
		if editor == "" {
			editor = strings.TrimSpace(os.Getenv("EDITOR"))
		}
		if editor == "" {
			editor = "vi"
		}
		cmd := exec.Command(editor, p)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return ExitFailed
		}
		if _, _, err := config.ReadFile(p); err != nil {
			fmt.Fprintf(stderr, "warning: %v\n", err)
			return ExitFailed
		}
		return ExitCompleted

	default:
		fmt.Fprintf(stderr, "unknown config subcommand %q\n\n", sub)
		printConfigUsage(stderr)
		return ExitUsage
	}
}

func printConfigUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  cobo config path [--scope global|project|local]
  cobo config list [--workspace DIR] [--trust] [--json]
  cobo config get [--workspace DIR] [--trust] [--json] <dot.key>
  cobo config set [--scope global|project|local] <dot.key> <value>
  cobo config validate [--workspace DIR]
  cobo config edit [--scope global|project|local]`)
}
