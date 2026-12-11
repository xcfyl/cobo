package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/credentials"
	"github.com/xcfyl/cobo/internal/adapters/sqlite"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/app/model"
	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/internal/eval"
)

func main() {
	os.Exit(runCLI(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func runCLI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage(stderr)
		return 2
	}
	switch args[0] {
	case "run":
		return cmdRun(ctx, args[1:], stdout, stderr)
	case "list":
		return cmdList(args[1:], stdout, stderr)
	case "compare":
		return cmdCompare(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  cobo-eval run --suite offline|benchmark [flags]
  cobo-eval list [--suite offline|benchmark] [--tasks evals/tasks]
  cobo-eval compare [flags] <baseline.json> <candidate.json>

Examples:
  cobo-eval run --suite offline --out offline.json
  cobo-eval run --suite benchmark --oracle --concurrency 4 --out oracle.json
  cobo-eval run --suite benchmark --protocol anthropic --url https://api.anthropic.com --model claude-sonnet-4-5 --out sonnet.json
  cobo-eval run --suite benchmark --profile "Anthropic" --label prompt-v2 --out v2.json
  cobo-eval compare --fail-on-regression baseline.json candidate.json`)
}

func gitShortCommit() string {
	out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func cmdList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	suite := fs.String("suite", "all", "Suite to list: all, offline, benchmark")
	tasksDir := fs.String("tasks", "evals/tasks", "Benchmark tasks directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *suite == "all" || *suite == "offline" {
		fmt.Fprintln(stdout, "=== Offline Reliability Suite ===")
		for _, c := range eval.OfflineCases() {
			fmt.Fprintf(stdout, "%-36s %-12s %s\n", c.ID, c.Category, c.Title)
		}
	}
	if *suite == "all" || *suite == "benchmark" {
		tasks, err := eval.LoadBenchmarkTasks(*tasksDir)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "=== Repository Benchmark Suite (%d tasks) ===\n", len(tasks))
		for _, t := range tasks {
			fmt.Fprintf(stdout, "%-36s %-12s %-4s %s\n", t.ID, t.Category, t.Language, t.Title)
		}
	}
	return 0
}

func loadProfileFromHome(homeDir, ref string) (app.Profile, string, error) {
	dir, err := config.HomeDir(homeDir)
	if err != nil {
		return app.Profile{}, "", err
	}
	store, err := sqlite.Open(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		return app.Profile{}, "", err
	}
	defer store.Close()
	creds, err := credentials.Open(filepath.Join(dir, "credentials.json"))
	if err != nil {
		return app.Profile{}, "", err
	}
	svc := model.New(store, store, nil, creds)
	var p app.Profile
	if strings.TrimSpace(ref) == "" {
		defID, err := svc.DefaultID()
		if err != nil || defID == "" {
			return app.Profile{}, "", errors.New("no default profile configured in COBO_HOME")
		}
		p, err = svc.Profile(defID)
		if err != nil {
			return app.Profile{}, "", err
		}
	} else {
		p, err = svc.ResolveProfile(ref)
		if err != nil {
			return app.Profile{}, "", err
		}
	}
	var key string
	if p.HasKey {
		key, err = svc.Credential(p.Credential)
		if err != nil {
			return app.Profile{}, "", err
		}
	}
	return p, key, nil
}

func cmdRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	suite := fs.String("suite", "offline", "Suite: offline or benchmark")
	tasksDir := fs.String("tasks", "evals/tasks", "Benchmark tasks directory")
	filter := fs.String("filter", "", "Optional comma-separated substring filter on case ID/category/language/title")
	label := fs.String("label", "", "Optional experiment label")
	concurrency := fs.Int("concurrency", 4, "Concurrent benchmark workers")
	timeout := fs.Duration("timeout", 3*time.Minute, "Per-task execution timeout")
	maxBudgetUSD := fs.Float64("max-budget-usd", 0, "Hard estimated USD budget cap across the whole benchmark run (0 disables)")
	reasoningEffort := fs.String("reasoning-effort", "", "Optional reasoningEffort override (off, low, medium, high, max)")
	deferBuiltins := fs.Bool("defer-builtins", true, "Defer low-frequency built-in tools behind search_tools to save input tokens")
	doomLoop := fs.Int("doom-loop", 3, "Doom-loop detection threshold (0 disables)")
	useOracle := fs.Bool("oracle", false, "Run benchmark suite with built-in mock-oracle steps")
	profileRef := fs.String("profile", "", "Saved Cobo profile ID or name from COBO_HOME")
	home := fs.String("home", "", "Override COBO_HOME directory")
	protocol := fs.String("protocol", "", "Model protocol (anthropic, chat-completions, responses)")
	baseURL := fs.String("url", "", "Provider base URL")
	modelID := fs.String("model", "", "Model ID")
	apiKeyEnv := fs.String("api-key-env", "", "Environment variable holding provider API key")
	contextWin := fs.Int("context", 128000, "Model context window")
	outputTok := fs.Int("output-tokens", 4096, "Model max output tokens")
	priceIn := fs.Float64("price-in", -1, "Override USD per 1M input tokens")
	priceOut := fs.Float64("price-out", -1, "Override USD per 1M output tokens")
	priceCacheRead := fs.Float64("price-cache-read", -1, "Override USD per 1M cache-read tokens")
	priceCacheWrite := fs.Float64("price-cache-write", -1, "Override USD per 1M cache-write tokens")
	outPath := fs.String("out", "", "Write JSON report to path")
	mdPath := fs.String("md", "", "Write Markdown report to path")
	tracePath := fs.String("trace", "", "Write benchmark timings and outcomes as JSONL (no prompts, arguments, or output)")
	failOnFail := fs.Bool("fail-on-fail", true, "Return non-zero exit code if any case fails")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	suiteName := strings.ToLower(strings.TrimSpace(*suite))
	if *tracePath != "" {
		if suiteName != "benchmark" {
			fmt.Fprintln(stderr, "error: --trace requires --suite benchmark")
			return 2
		}
		traceFile, resolveErr := filepath.Abs(*tracePath)
		if resolveErr != nil {
			fmt.Fprintln(stderr, "error resolving trace path:", resolveErr)
			return 2
		}
		for _, reportPath := range []string{*outPath, *mdPath} {
			if outputFile, err := filepath.Abs(reportPath); reportPath != "" && err == nil && outputFile == traceFile {
				fmt.Fprintln(stderr, "error: --trace must use a separate output file")
				return 2
			}
		}
	}

	commit := gitShortCommit()
	var (
		report eval.Report
		err    error
	)

	switch suiteName {
	case "offline":
		report = eval.RunOfflineSuite(ctx, *filter, *label, commit)
	case "benchmark":
		dl := *doomLoop
		opts := eval.BenchmarkOptions{
			TasksDir:             *tasksDir,
			Filter:               *filter,
			Label:                *label,
			GitCommit:            commit,
			Concurrency:          *concurrency,
			Timeout:              *timeout,
			UseOracle:            *useOracle,
			MaxBudgetUSD:         *maxBudgetUSD,
			DisableDeferBuiltins: !*deferBuiltins,
			DoomLoopThreshold:    &dl,
			Trace:                *tracePath != "",
		}
		if *priceIn >= 0 || *priceOut >= 0 || *priceCacheRead >= 0 || *priceCacheWrite >= 0 {
			p := eval.DefaultPricing(*modelID)
			if *priceIn >= 0 {
				p.InputPer1M = *priceIn
			}
			if *priceOut >= 0 {
				p.OutputPer1M = *priceOut
			}
			if *priceCacheRead >= 0 {
				p.CacheReadPer1M = *priceCacheRead
			}
			if *priceCacheWrite >= 0 {
				p.CacheWritePer1M = *priceCacheWrite
			}
			opts.Pricing = &p
		}
		if !*useOracle {
			if *modelID != "" && *baseURL != "" && *protocol != "" {
				envVar := strings.TrimSpace(*apiKeyEnv)
				if envVar == "" {
					if *protocol == "anthropic" {
						envVar = "ANTHROPIC_API_KEY"
					} else {
						envVar = "OPENAI_API_KEY"
					}
				}
				opts.APIKey = os.Getenv(envVar)
				opts.Profile = app.Profile{
					Name:     *protocol,
					Protocol: *protocol,
					URL:      *baseURL,
					Model:    *modelID,
					Context:  *contextWin,
					Output:   *outputTok,
				}
			} else {
				p, key, loadErr := loadProfileFromHome(*home, *profileRef)
				if loadErr != nil {
					fmt.Fprintf(stderr, "error resolving model profile: %v\n(pass --oracle for dry-run, --profile NAME, or --protocol/--url/--model)\n", loadErr)
					return 2
				}
				opts.Profile = p
				opts.APIKey = key
			}
			if eff := strings.ToLower(strings.TrimSpace(*reasoningEffort)); eff != "" {
				opts.Profile.ReasoningEffort = eff
			}
		}
		report, err = eval.RunBenchmarkSuite(ctx, opts)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
	default:
		fmt.Fprintf(stderr, "unsupported suite %q (use offline or benchmark)\n", *suite)
		return 2
	}

	if *outPath != "" {
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			fmt.Fprintln(stderr, "error encoding report:", err)
			return 1
		}
		if err := os.MkdirAll(filepath.Dir(*outPath), 0755); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if err := os.WriteFile(*outPath, append(raw, '\n'), 0644); err != nil {
			fmt.Fprintln(stderr, "error writing report:", err)
			return 1
		}
	}

	md := eval.FormatReportMarkdown(report)
	if *mdPath != "" {
		if err := os.MkdirAll(filepath.Dir(*mdPath), 0755); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if err := os.WriteFile(*mdPath, []byte(md), 0644); err != nil {
			fmt.Fprintln(stderr, "error writing markdown:", err)
			return 1
		}
	}
	if *tracePath != "" {
		if err := writeTrace(*tracePath, report); err != nil {
			fmt.Fprintln(stderr, "error writing trace:", err)
			return 1
		}
	}
	fmt.Fprint(stdout, md)

	if *failOnFail && report.Metrics.Failed > 0 {
		return 1
	}
	return 0
}

func writeTrace(path string, report eval.Report) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".cobo-eval-trace-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	writeErr := eval.WriteTrace(f, report)
	if closeErr := f.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		return writeErr
	}
	return os.Rename(f.Name(), path)
}

func cmdCompare(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	mdPath := fs.String("md", "", "Optional Markdown output file")
	jsonOut := fs.Bool("json", false, "Print comparison as JSON")
	maxPassDrop := fs.Float64("max-pass-drop", 0.0, "Maximum tolerated pass rate drop (0.0 - 1.0)")
	maxToolErrRise := fs.Float64("max-tool-err-rise", 0.05, "Maximum tolerated tool error rate rise")
	failOnReg := fs.Bool("fail-on-regression", true, "Exit non-zero if regression gate triggers")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(stderr, "usage: cobo-eval compare [flags] <baseline.json> <candidate.json>")
		return 2
	}
	var base, cand eval.Report
	for i, target := range []*eval.Report{&base, &cand} {
		raw, err := os.ReadFile(fs.Arg(i))
		if err != nil {
			fmt.Fprintf(stderr, "read %s: %v\n", fs.Arg(i), err)
			return 1
		}
		if err := json.Unmarshal(raw, target); err != nil {
			fmt.Fprintf(stderr, "parse %s: %v\n", fs.Arg(i), err)
			return 1
		}
	}
	cmp := eval.Compare(base, cand, eval.RegressionPolicy{
		MaxPassRateDrop:   *maxPassDrop,
		MaxToolErrorRise:  *maxToolErrRise,
		RequireAllOffline: true,
	})
	md := eval.FormatComparisonMarkdown(cmp)
	if *mdPath != "" {
		if err := os.MkdirAll(filepath.Dir(*mdPath), 0755); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if err := os.WriteFile(*mdPath, []byte(md), 0644); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(cmp)
	} else {
		fmt.Fprint(stdout, md)
	}
	if *failOnReg && cmp.Regressed {
		return 1
	}
	return 0
}
