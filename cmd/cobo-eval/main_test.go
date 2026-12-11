package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/eval"
)

func TestEvalCLIRunListAndCompareGate(t *testing.T) {
	tmp := t.TempDir()
	tasksDir := filepath.Join("..", "..", "evals", "tasks")

	// 1. list
	var out, errBuf bytes.Buffer
	if code := runCLI(context.Background(), []string{"list", "--tasks", tasksDir}, &out, &errBuf); code != 0 {
		t.Fatalf("list exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "offline-01-crash-recovery") || !strings.Contains(out.String(), "bench-18-tools-readonly-audit") {
		t.Fatalf("list output incomplete:\n%s", out.String())
	}

	// 2. run --suite offline -> writes JSON & MD, exits 0
	baseJSON := filepath.Join(tmp, "base.json")
	baseMD := filepath.Join(tmp, "base.md")
	out.Reset()
	errBuf.Reset()
	if code := runCLI(context.Background(), []string{"run", "--suite", "offline", "--label", "base", "--out", baseJSON, "--md", baseMD}, &out, &errBuf); code != 0 {
		t.Fatalf("offline run exit=%d stderr=%s\n%s", code, errBuf.String(), out.String())
	}
	if _, err := os.Stat(baseMD); err != nil {
		t.Fatalf("markdown report not written: %v", err)
	}

	// 3. run --suite benchmark --oracle --filter bench-01 -> exits 0
	benchJSON := filepath.Join(tmp, "bench.json")
	out.Reset()
	errBuf.Reset()
	if code := runCLI(context.Background(), []string{"run", "--suite", "benchmark", "--tasks", tasksDir, "--oracle", "--filter", "bench-01", "--out", benchJSON}, &out, &errBuf); code != 0 {
		t.Fatalf("bench run exit=%d stderr=%s\n%s", code, errBuf.String(), out.String())
	}

	// 4. compare identical reports -> exits 0 (PASS)
	out.Reset()
	errBuf.Reset()
	if code := runCLI(context.Background(), []string{"compare", "--fail-on-regression", baseJSON, baseJSON}, &out, &errBuf); code != 0 {
		t.Fatalf("identical compare exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	// 5. compare with simulated regression -> exits 1 (REGRESSION)
	raw, err := os.ReadFile(baseJSON)
	if err != nil {
		t.Fatal(err)
	}
	var reg eval.Report
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	reg.Results[0].Passed = false
	reg.Results[0].Error = "simulated regression"
	reg.Metrics = eval.Summarize(reg.Results)
	regJSON := filepath.Join(tmp, "reg.json")
	regBytes, _ := json.MarshalIndent(reg, "", "  ")
	if err := os.WriteFile(regJSON, regBytes, 0644); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errBuf.Reset()
	if code := runCLI(context.Background(), []string{"compare", "--fail-on-regression", baseJSON, regJSON}, &out, &errBuf); code != 1 {
		t.Fatalf("expected regression exit code 1, got %d; stdout=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "REGRESSION") {
		t.Fatalf("expected REGRESSION in compare output:\n%s", out.String())
	}

	// 6. --trace writes JSONL for benchmark suite and rejects invalid flag combinations
	traceFile := filepath.Join(tmp, "bench.trace.jsonl")
	out.Reset()
	errBuf.Reset()
	if code := runCLI(context.Background(), []string{"run", "--suite", "benchmark", "--tasks", tasksDir, "--oracle", "--filter", "bench-01", "--out", benchJSON, "--trace", traceFile}, &out, &errBuf); code != 0 {
		t.Fatalf("bench trace run exit=%d stderr=%s", code, errBuf.String())
	}
	traceRaw, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("read trace: %v", err)
	}
	if !strings.Contains(string(traceRaw), `"kind":"case_finished"`) || !strings.Contains(string(traceRaw), `"stopReason":"passed"`) {
		t.Fatalf("unexpected trace contents:\n%s", traceRaw)
	}
	if code := runCLI(context.Background(), []string{"run", "--suite", "offline", "--trace", traceFile}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 for --trace with offline suite, got %d", code)
	}
	if code := runCLI(context.Background(), []string{"run", "--suite", "benchmark", "--oracle", "--out", traceFile, "--trace", traceFile}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 when --trace collides with --out, got %d", code)
	}
}
