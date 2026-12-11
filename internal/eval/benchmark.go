package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/localtool"
	"github.com/xcfyl/cobo/internal/adapters/provider"
	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/agent/agenttest"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/app/model"
)

type VerifySpec struct {
	Program        string   `json:"program"`
	Args           []string `json:"args,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
}

type OracleStep struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args"`
}

type BenchmarkTask struct {
	ID                     string       `json:"id"`
	Title                  string       `json:"title"`
	Category               string       `json:"category"`
	Language               string       `json:"language"`
	Mode                   string       `json:"mode,omitempty"` // default "workspace-write"
	MaxTurns               int          `json:"maxTurns,omitempty"`
	ContextWindow          int          `json:"contextWindow,omitempty"`
	OutputBudget           int          `json:"outputBudget,omitempty"`
	Prompt                 string       `json:"prompt"`
	Verify                 *VerifySpec  `json:"verify,omitempty"`
	ExpectResponseContains []string     `json:"expectResponseContains,omitempty"`
	OracleSteps            []OracleStep `json:"oracleSteps,omitempty"`
	OracleFinalText        string       `json:"oracleFinalText,omitempty"`
	Dir                    string       `json:"-"`
}

func LoadBenchmarkTasks(rootDir string) ([]BenchmarkTask, error) {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil, fmt.Errorf("read tasks directory %s: %w", rootDir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var tasks []BenchmarkTask
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(rootDir, entry.Name())
		manifestPath := filepath.Join(dir, "task.json")
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read %s: %w", manifestPath, err)
		}
		var task BenchmarkTask
		if err := json.Unmarshal(raw, &task); err != nil {
			return nil, fmt.Errorf("parse %s: %w", manifestPath, err)
		}
		if strings.TrimSpace(task.ID) == "" {
			task.ID = entry.Name()
		}
		if task.Mode == "" {
			task.Mode = workspace.ModeWorkspaceWrite
		}
		if task.MaxTurns <= 0 {
			task.MaxTurns = 16
		}
		task.Dir = dir
		tasks = append(tasks, task)
	}
	if len(tasks) == 0 {
		return nil, fmt.Errorf("no benchmark tasks found under %s", rootDir)
	}
	return tasks, nil
}

type BenchmarkOptions struct {
	TasksDir             string
	Filter               string // optional comma-separated substring filters matched against ID/category/language/title
	Label                string
	GitCommit            string
	Concurrency          int
	Timeout              time.Duration
	UseOracle            bool
	Profile              app.Profile
	APIKey               string
	Pricing              *Pricing
	AllowNet             bool
	MaxBudgetUSD         float64 // optional suite-wide hard USD cap (0 disables)
	DisableDeferBuiltins bool    // false (default) defers low-frequency built-in tools like cobod
	DoomLoopThreshold    *int    // nil defaults to 3; 0 disables
	Trace                bool
}

type suiteBudget struct {
	mu    sync.Mutex
	limit float64
	spent float64
}

func (b *suiteBudget) exceeded() (bool, float64) {
	if b == nil || b.limit <= 0 {
		return false, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spent >= b.limit, b.spent
}

func (b *suiteBudget) add(delta float64) {
	if b == nil || delta <= 0 {
		return
	}
	b.mu.Lock()
	b.spent += delta
	b.mu.Unlock()
}

func matchesFilter(haystack, rawFilter string) bool {
	rawFilter = strings.TrimSpace(rawFilter)
	if rawFilter == "" {
		return true
	}
	hay := strings.ToLower(haystack)
	for _, tok := range strings.Split(rawFilter, ",") {
		tok = strings.ToLower(strings.TrimSpace(tok))
		if tok != "" && strings.Contains(hay, tok) {
			return true
		}
	}
	return false
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func runVerify(ctx context.Context, wsDir string, spec VerifySpec) (string, error) {
	timeout := time.Duration(spec.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	vctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(vctx, spec.Program, spec.Args...)
	cmd.Dir = wsDir
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return strings.TrimSpace(buf.String()), err
}

func buildOracleModel(task BenchmarkTask) agent.Model {
	steps := make([]agenttest.Step, 0, len(task.OracleSteps)+1)
	for i, s := range task.OracleSteps {
		args := s.Args
		if len(bytes.TrimSpace(args)) == 0 {
			args = json.RawMessage(`{}`)
		}
		cacheRead := 0
		if i > 0 {
			cacheRead = 800 + i*200
		}
		inTok := 1200 + i*300
		if task.ContextWindow > 0 {
			// Keep oracle token accounting realistic on tight-window compaction tasks
			// so Loop's ratio calibration stays near 1.0 instead of halving to 0.5.
			inTok = 2600 + i*1600
		}
		steps = append(steps, agenttest.Step{
			Reply: agent.Reply{
				Calls: []agent.Call{{Name: s.Tool, Args: args}},
				Usage: agent.Usage{
					InputTokens:     inTok,
					OutputTokens:    80,
					CacheReadTokens: cacheRead,
				},
			},
		})
	}
	finalText := task.OracleFinalText
	if finalText == "" {
		finalText = "Completed " + task.ID
	}
	steps = append(steps, agenttest.Step{
		Reply: agent.Reply{
			Text: finalText,
			Usage: agent.Usage{
				InputTokens:     1400 + len(task.OracleSteps)*200,
				OutputTokens:    90,
				CacheReadTokens: 1000 + len(task.OracleSteps)*150,
			},
		},
	})
	return &agenttest.Model{
		CompactReply: "Compacted summary retaining task goal: " + task.Title,
		Steps:        steps,
	}
}

func runBenchmarkTask(ctx context.Context, task BenchmarkTask, opts BenchmarkOptions, budget *suiteBudget) (res CaseResult) {
	start := time.Now()
	res = CaseResult{
		ID:       task.ID,
		Title:    task.Title,
		Category: task.Category,
	}
	if over, spent := budget.exceeded(); over {
		res.Skipped = true
		res.Error = fmt.Sprintf("skipped: suite budget exhausted ($%.4f / $%.4f)", spent, budget.limit)
		return res
	}

	tmpDir, err := os.MkdirTemp("", "cobo-bench-"+task.ID+"-*")
	if err != nil {
		res.Error = err.Error()
		res.StopReason = "setup_error"
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer os.RemoveAll(tmpDir)

	srcWS := filepath.Join(task.Dir, "workspace")
	if err := copyTree(srcWS, tmpDir); err != nil {
		res.Error = fmt.Sprintf("copy workspace: %v", err)
		res.StopReason = "setup_error"
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	taskCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var mdl agent.Model
	modelName := opts.Profile.Model
	if opts.UseOracle {
		mdl = buildOracleModel(task)
		modelName = "mock-oracle"
	} else {
		var openErr error
		mdl, openErr = provider.New().New(opts.Profile, opts.APIKey)
		if openErr != nil {
			res.Error = fmt.Sprintf("open model: %v", openErr)
			res.StopReason = "setup_error"
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
	}

	spillDir, err := os.MkdirTemp("", "cobo-bench-spill-"+task.ID+"-*")
	if err == nil {
		defer os.RemoveAll(spillDir)
	}
	env, err := (localtool.Factory{}).Build(taskCtx, tmpDir, app.BuildOptions{
		Mode:              task.Mode,
		AllowNetwork:      opts.AllowNet,
		Protocol:          opts.Profile.Protocol,
		ModelName:         modelName,
		ToolStyle:         model.ResolveToolStyle(opts.Profile.Protocol, modelName, opts.Profile.Compat),
		SpillDir:          spillDir,
		DeferBuiltinTools: !opts.DisableDeferBuiltins,
		RequireReadBefore: !opts.UseOracle,
	})
	if err != nil {
		res.Error = fmt.Sprintf("build workspace tools: %v", err)
		res.StopReason = "setup_error"
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if env.Cleanup != nil {
		defer env.Cleanup()
	}

	rec := newBenchmarkRecorder(task.Prompt, env.Tools, start, opts.Trace)
	defer func() {
		res.ToolOutcomes = &rec.outcomes
		res.MicroCompactions = rec.microCompactions
		res.CompactionMs = rec.compactionMs
		res.Trace = rec.timeline
	}()
	var usage agent.Usage
	window := opts.Profile.Context
	if task.ContextWindow > 0 && (window == 0 || task.ContextWindow < window) {
		window = task.ContextWindow
	}
	if window == 0 {
		window = 64000
	}
	outBudget := opts.Profile.Output
	if task.OutputBudget > 0 && (outBudget == 0 || task.OutputBudget < outBudget) {
		outBudget = task.OutputBudget
	}
	if outBudget == 0 {
		outBudget = 4096
	}

	doomThreshold := 3
	if opts.DoomLoopThreshold != nil {
		doomThreshold = *opts.DoomLoopThreshold
	}
	var checkBudget agent.BudgetChecker
	if budget != nil && budget.limit > 0 {
		checkBudget = func(context.Context) error {
			if over, spent := budget.exceeded(); over {
				return fmt.Errorf("%w: eval suite spent $%.4f / max-budget-usd $%.4f", agent.ErrCostLimit, spent, budget.limit)
			}
			return nil
		}
	}
	runCtx := agent.WithSessionCacheKey(taskCtx, "eval-"+task.ID)
	loop := &agent.Loop{
		Model:       mdl,
		Tools:       env.Tools,
		Recorder:    rec,
		CheckBudget: checkBudget,
		Observe: func(ev agent.Event) {
			rec.observe(ev)
			if f, ok := ev.(agent.ModelFinished); ok {
				usage.Add(f.Usage)
				if budget != nil {
					budget.add(EstimateCostUSD(modelName, f.Usage, opts.Pricing))
				}
			}
		},
		Before: func(_ context.Context, ch agent.Check) (agent.Decision, error) {
			if task.Mode == workspace.ModeReadOnly && ch.Spec.Effect == agent.Writes {
				return agent.Decision{Verdict: agent.Deny, Reason: "read-only mode blocks writes"}, nil
			}
			return agent.Decision{Verdict: agent.Allow}, nil
		},
		Config: agent.Config{
			Instructions:      env.Instructions,
			ToolInstructions:  env.ToolInstructions,
			LedgerUpdater:     app.UpdateWorkLedger,
			ClassifyStep:      app.ClassifyStep,
			OutputSpillDir:    spillDir,
			Window:            window,
			Output:            outBudget,
			MaxTurns:          task.MaxTurns,
			DoomLoopThreshold: doomThreshold,
		},
	}

	out, runErr := loop.Run(runCtx, rec.State(env.Tools.Digests()))
	metrics := collectRecorderMetrics(rec.Recorder, usage)
	res.Turns = metrics.Turns
	res.ToolCalls = metrics.ToolCalls
	res.ToolErrors = metrics.ToolErrors
	res.Compactions = metrics.Compactions
	res.Usage = metrics.Usage
	res.EstimatedCost = EstimateCostUSD(modelName, res.Usage, opts.Pricing)
	res.DurationMs = time.Since(start).Milliseconds()

	if runErr != nil {
		res.Error = fmt.Sprintf("agent loop: %v", runErr)
		res.StopReason = classifyRunError(runErr)
		return res
	}
	if out.Kind != agent.Finished {
		res.Error = fmt.Sprintf("unexpected loop outcome: %v", out.Kind)
		res.StopReason = "paused"
		return res
	}

	// Verify final assistant response expectations (for read-only/audit tasks).
	if len(task.ExpectResponseContains) > 0 {
		var finalText string
		for i := len(rec.Entries) - 1; i >= 0; i-- {
			if rec.Entries[i].Role == "assistant" && strings.TrimSpace(rec.Entries[i].Text) != "" {
				finalText = rec.Entries[i].Text
				break
			}
		}
		lower := strings.ToLower(finalText)
		for _, needle := range task.ExpectResponseContains {
			if !strings.Contains(lower, strings.ToLower(needle)) {
				res.Error = fmt.Sprintf("final response missing expected finding %q", needle)
				res.StopReason = "missing_finding"
				return res
			}
		}
	}

	// Run automated verification command in the modified workspace.
	if task.Verify != nil && strings.TrimSpace(task.Verify.Program) != "" {
		verifyStart := time.Now()
		vOut, vErr := runVerify(taskCtx, tmpDir, *task.Verify)
		rec.verification(verifyStart, vErr)
		res.VerifyOutput = vOut
		if vErr != nil {
			if vOut != "" {
				res.Error = fmt.Sprintf("verify failed (%v): %s", vErr, truncateStr(vOut, 400))
			} else {
				res.Error = fmt.Sprintf("verify failed: %v", vErr)
			}
			res.StopReason = "verify_failed"
			return res
		}
	}

	res.Passed = true
	res.StopReason = "passed"
	return res
}

// VerifyTaskInitialState checks that a coding task with a Verify command fails
// on its unpatched initial workspace (ensuring no trivially passing benchmarks).
func VerifyTaskInitialState(ctx context.Context, task BenchmarkTask) error {
	if task.Verify == nil || strings.TrimSpace(task.Verify.Program) == "" || task.Mode == workspace.ModeReadOnly {
		return nil
	}
	tmpDir, err := os.MkdirTemp("", "cobo-bench-init-"+task.ID+"-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	if err := copyTree(filepath.Join(task.Dir, "workspace"), tmpDir); err != nil {
		return err
	}
	if out, err := runVerify(ctx, tmpDir, *task.Verify); err == nil {
		return fmt.Errorf("task %s unexpectedly passed verify BEFORE any agent edits:\n%s", task.ID, out)
	}
	return nil
}

func RunBenchmarkSuite(ctx context.Context, opts BenchmarkOptions) (Report, error) {
	allTasks, err := LoadBenchmarkTasks(opts.TasksDir)
	if err != nil {
		return Report{}, err
	}
	var tasks []BenchmarkTask
	for _, t := range allTasks {
		if !matchesFilter(t.ID+" "+t.Category+" "+t.Language+" "+t.Title, opts.Filter) {
			continue
		}
		tasks = append(tasks, t)
	}
	if len(tasks) == 0 {
		return Report{}, errors.New("no benchmark tasks matched filter")
	}

	concurrency := opts.Concurrency
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency > len(tasks) {
		concurrency = len(tasks)
	}

	results := make([]CaseResult, len(tasks))
	jobs := make(chan int, len(tasks))
	for i := range tasks {
		jobs <- i
	}
	close(jobs)

	var budget *suiteBudget
	if opts.MaxBudgetUSD > 0 {
		budget = &suiteBudget{limit: opts.MaxBudgetUSD}
	}
	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				results[idx] = runBenchmarkTask(ctx, tasks[idx], opts, budget)
			}
		}()
	}
	wg.Wait()

	provName := opts.Profile.Name
	modelName := opts.Profile.Model
	proto := opts.Profile.Protocol
	if opts.UseOracle {
		provName = "mock-oracle"
		modelName = "mock-oracle"
		proto = "oracle"
	}
	return NewReport("benchmark", opts.Label, provName, modelName, proto, opts.GitCommit, results), nil
}

func truncateStr(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + "…"
}
