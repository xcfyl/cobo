package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverInstructionsHierarchyAndDedup(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	sub := filepath.Join(repo, "services", "api")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(home, "AGENTS.md"), "global guidance")
	writeTestFile(t, filepath.Join(repo, "AGENTS.md"), "repo root agents")
	writeTestFile(t, filepath.Join(repo, "AGENTS.override.md"), "repo override agents")
	// Identical content in CLAUDE.md should be deduplicated.
	writeTestFile(t, filepath.Join(repo, "CLAUDE.md"), "repo root agents\n")
	writeTestFile(t, filepath.Join(repo, "CLAUDE.local.md"), "repo claude local")
	writeTestFile(t, filepath.Join(repo, ".cobo", "AGENTS.md"), "repo cobo agents")
	writeTestFile(t, filepath.Join(repo, "services", "CLAUDE.md"), "services claude")
	writeTestFile(t, filepath.Join(sub, "AGENTS.md"), "api agents")
	// Symlink CLAUDE.md -> AGENTS.md should be deduplicated.
	if err := os.Symlink(filepath.Join(sub, "AGENTS.md"), filepath.Join(sub, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(sub, ".cobo", "AGENTS.md"), "api cobo agents")

	got := DiscoverInstructions(sub, home)
	wantOrder := []string{
		"--- global/AGENTS.md ---\nglobal guidance",
		"--- AGENTS.md ---\nrepo root agents",
		"--- AGENTS.override.md ---\nrepo override agents",
		"--- CLAUDE.local.md ---\nrepo claude local",
		"--- .cobo/AGENTS.md ---\nrepo cobo agents",
		"--- services/CLAUDE.md ---\nservices claude",
		"--- services/api/AGENTS.md ---\napi agents",
		"--- services/api/.cobo/AGENTS.md ---\napi cobo agents",
	}
	prev := -1
	for _, want := range wantOrder {
		idx := strings.Index(got, want)
		if idx <= prev {
			t.Fatalf("missing or out-of-order %q in:\n%s", want, got)
		}
		prev = idx
	}
	if strings.Count(got, "repo root agents") != 1 {
		t.Fatalf("identical CLAUDE.md was not deduplicated:\n%s", got)
	}
	if strings.Count(got, "api agents") != 1 {
		t.Fatalf("symlinked CLAUDE.md was not deduplicated:\n%s", got)
	}
}

func TestDiscoverInstructionsGlobalCandidatesAndIsolation(t *testing.T) {
	fakeOSHome := t.TempDir()
	origUserHome := userHomeDir
	userHomeDir = func() (string, error) { return fakeOSHome, nil }
	t.Cleanup(func() { userHomeDir = origUserHome })

	coboHome := filepath.Join(fakeOSHome, ".cobo")
	writeTestFile(t, filepath.Join(coboHome, "AGENTS.md"), "cobo global")
	writeTestFile(t, filepath.Join(fakeOSHome, ".agents", "AGENTS.md"), "agents global")
	// Identical content in ~/.claude/CLAUDE.md should deduplicate against ~/.agents/AGENTS.md.
	writeTestFile(t, filepath.Join(fakeOSHome, ".claude", "CLAUDE.md"), "agents global\n")
	writeTestFile(t, filepath.Join(fakeOSHome, ".codex", "AGENTS.md"), "codex global")

	ws := t.TempDir()
	writeTestFile(t, filepath.Join(ws, "AGENTS.md"), "workspace rules")

	got := DiscoverInstructions(ws, coboHome)
	for _, want := range []string{
		"--- global/AGENTS.md ---\ncobo global",
		"--- ~/.agents/AGENTS.md ---\nagents global",
		"--- ~/.codex/AGENTS.md ---\ncodex global",
		"--- AGENTS.md ---\nworkspace rules",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Count(got, "agents global") != 1 {
		t.Fatalf("expected ~/.claude/CLAUDE.md duplicate skipped:\n%s", got)
	}

	// Symlinked ~/.codex/AGENTS.md -> ~/.cobo/AGENTS.md deduplicates via os.SameFile.
	if err := os.Remove(filepath.Join(fakeOSHome, ".codex", "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(coboHome, "AGENTS.md"), filepath.Join(fakeOSHome, ".codex", "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	got = DiscoverInstructions(ws, coboHome)
	if strings.Count(got, "cobo global") != 1 {
		t.Fatalf("expected symlinked codex AGENTS.md skipped:\n%s", got)
	}

	// Isolated temp homeDir outside OS home must NOT pick up ~/.agents, ~/.claude, or ~/.codex.
	isolatedHome := t.TempDir()
	writeTestFile(t, filepath.Join(isolatedHome, "AGENTS.md"), "isolated only")
	gotIsolated := DiscoverInstructions(ws, isolatedHome)
	if !strings.Contains(gotIsolated, "isolated only") || strings.Contains(gotIsolated, "agents global") {
		t.Fatalf("isolated home leaked OS home files:\n%s", gotIsolated)
	}

	// Empty homeDir skips all global candidates.
	gotEmpty := DiscoverInstructions(ws, "")
	if strings.Contains(gotEmpty, "cobo global") || strings.Contains(gotEmpty, "agents global") {
		t.Fatalf("empty homeDir leaked global files:\n%s", gotEmpty)
	}
}

func TestDiscoverInstructionsNonGitAndBudgets(t *testing.T) {
	t.Run("non-git workspace does not read parent directory", func(t *testing.T) {
		parent := t.TempDir()
		child := filepath.Join(parent, "work")
		writeTestFile(t, filepath.Join(parent, "AGENTS.md"), "parent secret")
		writeTestFile(t, filepath.Join(child, "AGENTS.md"), "child only")
		got := DiscoverInstructions(child, "")
		if !strings.Contains(got, "child only") || strings.Contains(got, "parent secret") {
			t.Fatalf("unexpected non-git discovery:\n%s", got)
		}
	})

	t.Run("enforces raised 24KB per-file and 40KB total byte limits", func(t *testing.T) {
		if maxInstructionFileBytes != 24*1024 || maxInstructionTotalBytes != 40*1024 {
			t.Fatalf("unexpected limits: file=%d total=%d", maxInstructionFileBytes, maxInstructionTotalBytes)
		}
		ws := t.TempDir()
		// 20KB fits without per-file truncation under the new 24KB limit.
		writeTestFile(t, filepath.Join(ws, "AGENTS.md"), strings.Repeat("a", 20*1024))
		single := DiscoverInstructions(ws, "")
		if strings.Contains(single, "[instructions truncated]") {
			t.Fatalf("20KB single file should not be truncated under 24KB per-file limit")
		}

		// 28KB file truncates at 24KB; second 28KB file hits 40KB total; third is omitted.
		writeTestFile(t, filepath.Join(ws, "AGENTS.md"), strings.Repeat("Z", 28*1024))
		writeTestFile(t, filepath.Join(ws, "CLAUDE.md"), strings.Repeat("Q", 28*1024))
		writeTestFile(t, filepath.Join(ws, ".cobo", "AGENTS.md"), "overflow file")
		got := DiscoverInstructions(ws, "")
		if len(got) > maxInstructionTotalBytes+512 {
			t.Fatalf("instructions exceeded budget: len=%d", len(got))
		}
		if strings.Count(got, "Z") != maxInstructionFileBytes {
			t.Fatalf("first file length = %d, want %d", strings.Count(got, "Z"), maxInstructionFileBytes)
		}
		if !strings.Contains(got, "[instructions truncated]") || !strings.Contains(got, "[additional project instructions omitted due to size limit]") {
			t.Fatalf("expected truncation markers in:\n%s", got[len(got)-200:])
		}
		if strings.Contains(got, "overflow file") {
			t.Fatal("third file should have been omitted after hitting total budget")
		}
	})
}

func TestDiscoverInstructionsImportsDepthCyclesAndSafety(t *testing.T) {
	parent := t.TempDir()
	ws := filepath.Join(parent, "ws")
	writeTestFile(t, filepath.Join(parent, "outside.md"), "SECRET OUTSIDE")
	writeTestFile(t, filepath.Join(ws, "AGENTS.md"), strings.Join([]string{
		"top line",
		"@docs/l1.md",
		"@../outside.md",
		"@escape-link.md",
		"@missing.md",
		"@binary.dat",
		"@badutf8.txt",
		"```markdown",
		"@docs/in-fence.md",
		"```",
		"bottom line",
	}, "\n"))
	writeTestFile(t, filepath.Join(ws, "docs", "l1.md"), "level 1\n@l2.md\n@../AGENTS.md")
	writeTestFile(t, filepath.Join(ws, "docs", "l2.md"), "level 2\n@sub/l3.md\n@l1.md")
	writeTestFile(t, filepath.Join(ws, "docs", "sub", "l3.md"), "level 3\n@l4.md")
	writeTestFile(t, filepath.Join(ws, "docs", "sub", "l4.md"), "level 4 SHOULD NOT EXPAND")
	writeTestFile(t, filepath.Join(ws, "docs", "in-fence.md"), "FENCE SHOULD NOT EXPAND")
	if err := os.WriteFile(filepath.Join(ws, "binary.dat"), []byte("abc\x00def"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "badutf8.txt"), []byte{0xff, 0xfe, 'x'}, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(parent, "outside.md"), filepath.Join(ws, "escape-link.md")); err != nil {
		t.Fatal(err)
	}

	got := DiscoverInstructions(ws, "")
	for _, want := range []string{"top line", "level 1", "level 2", "level 3", "@l4.md", "@missing.md", "@docs/in-fence.md", "bottom line"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	for _, forbidden := range []string{"SECRET OUTSIDE", "level 4 SHOULD NOT EXPAND", "FENCE SHOULD NOT EXPAND", "abc\x00def"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("unexpected %q in:\n%s", forbidden, got)
		}
	}
	if strings.Count(got, "level 1") != 1 || strings.Count(got, "top line") != 1 {
		t.Fatalf("cycle was not deduplicated:\n%s", got)
	}

	// Expanded imports are bounded by maxInstructionFileBytes.
	wsBound := t.TempDir()
	writeTestFile(t, filepath.Join(wsBound, "AGENTS.md"), "@big1.md\n@big2.md")
	writeTestFile(t, filepath.Join(wsBound, "big1.md"), strings.Repeat("x", 18*1024))
	writeTestFile(t, filepath.Join(wsBound, "big2.md"), strings.Repeat("y", 18*1024))
	gotBound := DiscoverInstructions(wsBound, "")
	if !strings.Contains(gotBound, "[instructions truncated]") {
		t.Fatal("expected expanded import exceeding per-file limit to truncate")
	}
	if strings.Count(gotBound, "x")+strings.Count(gotBound, "y") > maxInstructionFileBytes {
		t.Fatalf("expanded content exceeded maxInstructionFileBytes")
	}

	// Multi-byte UTF-8 boundary truncation preserves valid UTF-8.
	wsUTF8 := t.TempDir()
	writeTestFile(t, filepath.Join(wsUTF8, "AGENTS.md"), "@zh.md")
	writeTestFile(t, filepath.Join(wsUTF8, "zh.md"), strings.Repeat("中", 9000)) // 27000 bytes > 24576
	gotUTF8 := DiscoverInstructions(wsUTF8, "")
	if !strings.Contains(gotUTF8, "中") || !strings.Contains(gotUTF8, "[instructions truncated]") {
		t.Fatalf("expected valid truncated multi-byte UTF-8 import")
	}
}

func TestPathRulesAndSubdirTracker(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	// Root instruction file (already loaded initially; must NOT be emitted by SubdirTracker).
	writeTestFile(t, filepath.Join(ws, "AGENTS.md"), "root instructions")

	// Global unscoped and scoped rules in <homeDir>/rules/*.md.
	writeTestFile(t, filepath.Join(home, "rules", "always.md"), "global unscoped rule")
	writeTestFile(t, filepath.Join(home, "rules", "sql.md"), "---\npaths: [\"*.sql\"]\n---\nuse parameterized queries")

	// Workspace rules in .cobo/rules and .claude/rules.
	writeTestFile(t, filepath.Join(ws, ".cobo", "rules", "general.md"), "cobo unscoped rule")
	writeTestFile(t, filepath.Join(ws, ".cobo", "rules", "go.md"), "---\npaths:\n  - \"*.go\"\n  - \"internal/**\"\n---\nwrap errors with %w")
	writeTestFile(t, filepath.Join(ws, ".claude", "rules", "ts.md"), "---\npaths: \"ui/**/*.ts\"\n---\nprefer strict types")
	writeTestFile(t, filepath.Join(ws, ".claude", "rules", "claude-global.md"), "---\ndescription: always on\n---\nclaude unscoped rule")

	// Subdirectory instructions.
	writeTestFile(t, filepath.Join(ws, "internal", "AGENTS.md"), "internal guidance")
	writeTestFile(t, filepath.Join(ws, "internal", "api", "CLAUDE.local.md"), "api local\n@extra.md")
	writeTestFile(t, filepath.Join(ws, "internal", "api", "extra.md"), "api imported extra")
	// Duplicate of root AGENTS.md in subdir should be deduplicated.
	writeTestFile(t, filepath.Join(ws, "internal", "CLAUDE.md"), "root instructions")

	// Initial discovery includes unscoped rules and excludes path-scoped rules.
	initial := DiscoverInstructions(ws, home)
	for _, want := range []string{
		"--- global/rules/always.md ---\nglobal unscoped rule",
		"--- .cobo/rules/general.md ---\ncobo unscoped rule",
		"--- .claude/rules/claude-global.md ---\nclaude unscoped rule",
	} {
		if !strings.Contains(initial, want) {
			t.Fatalf("initial discovery missing %q:\n%s", want, initial)
		}
	}
	for _, scoped := range []string{"use parameterized queries", "wrap errors with %w", "prefer strict types", "internal guidance"} {
		if strings.Contains(initial, scoped) {
			t.Fatalf("initial discovery should not include scoped/subdir %q:\n%s", scoped, initial)
		}
	}

	tracker := NewSubdirTracker(ws, home)

	// Accessing a root README emits nothing (no subdir, no matching rule, root already loaded).
	if got := tracker.ForFile("README.md"); got != "" {
		t.Fatalf("expected empty for README.md, got:\n%s", got)
	}

	// Accessing internal/api/handler.go emits internal/AGENTS.md, internal/api/CLAUDE.local.md (with @extra.md), and .cobo/rules/go.md.
	got := tracker.ForFile("internal/api/handler.go")
	wantOrder := []string{
		"--- internal/AGENTS.md ---\ninternal guidance",
		"--- internal/api/CLAUDE.local.md ---\napi local\napi imported extra",
		"--- .cobo/rules/go.md ---\nwrap errors with %w",
	}
	prev := -1
	for _, want := range wantOrder {
		idx := strings.Index(got, want)
		if idx <= prev {
			t.Fatalf("missing or out-of-order %q in:\n%s", want, got)
		}
		prev = idx
	}
	if strings.Contains(got, "root instructions") {
		t.Fatalf("duplicate root instructions should not be re-emitted:\n%s", got)
	}

	// Re-accessing the same file or sibling file does NOT re-emit already emitted items.
	if again := tracker.ForFile("internal/api/other.go"); again != "" {
		t.Fatalf("expected empty on repeat access, got:\n%s", again)
	}

	// Accessing another subdir matching ** glob emits only the unemitted TS rule.
	gotTS := tracker.ForFile("ui/src/app/index.ts")
	if !strings.Contains(gotTS, "--- .claude/rules/ts.md ---\nprefer strict types") {
		t.Fatalf("expected TS rule, got:\n%s", gotTS)
	}

	// Global scoped rule matches *.sql.
	gotSQL := tracker.ForFile("migrations/001.sql")
	if !strings.Contains(gotSQL, "--- global/rules/sql.md ---\nuse parameterized queries") {
		t.Fatalf("expected SQL rule, got:\n%s", gotSQL)
	}

	// Escaping paths or .git paths return empty string.
	for _, bad := range []string{"", ".", "../outside.go", ".git/config", "/etc/passwd"} {
		if got := tracker.ForFile(bad); got != "" {
			t.Fatalf("expected empty for %q, got:\n%s", bad, got)
		}
	}
}

func TestSubdirTrackerConcurrentDedup(t *testing.T) {
	ws := t.TempDir()
	writeTestFile(t, filepath.Join(ws, "pkg", "sub", "AGENTS.md"), "sub once")
	writeTestFile(t, filepath.Join(ws, ".cobo", "rules", "go.md"), "---\npaths: [\"pkg/**\"]\n---\nrule once")

	tracker := NewSubdirTracker(ws, "")
	const workers = 16
	results := make([]string, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			results[idx] = tracker.ForFile("pkg/sub/file.go")
		}(i)
	}
	wg.Wait()

	subHits, ruleHits := 0, 0
	for _, r := range results {
		subHits += strings.Count(r, "sub once")
		ruleHits += strings.Count(r, "rule once")
	}
	if subHits != 1 || ruleHits != 1 {
		t.Fatalf("expected each item emitted exactly once under concurrency, got sub=%d rule=%d", subHits, ruleHits)
	}
}
