package tui_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// TestArchitectureDAGAndPurity enforces the 4-layer dependency hierarchy,
// zero internal/ imports, zero COBO_* env leaks, and zero hardcoded Han UI
// text outside pkg/tui/i18n.
func TestArchitectureDAGAndPurity(t *testing.T) {
	const mod = "github.com/xcfyl/cobo/pkg/tui"
	layer := map[string]int{
		// Layer 0 · Core Rendering & Terminal Engine
		"color":   0,
		"hitgrid": 0,
		"anim":    0,
		"text":    0,
		"input":   0,
		"term":    0,
		"buffer":  0,
		"render":  0,
		"image":   0,
		// Layer 1 · Retained Component Runtime
		"state":  1,
		"i18n":   1,
		"theme":  1,
		"layout": 1,
		"scene":  1,
		"ui":     1,
		// Layer 2 · Rich Content Engines & General Widgets
		"syntax":     2,
		"diffview":   2,
		"markdown":   2,
		"edit":       2,
		"selection":  2,
		"toolrender": 2,
		"widget":     2,
		// Layer 3 · Agent UI Kit, Gallery, Facade, Testkit
		"agentkit": 3,
		"gallery":  3,
		"testkit":  3,
		"":         3, // root facade pkg/tui
	}

	cmd := exec.Command("go", "list", "-json", "./...")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -json ./... failed: %v", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for dec.More() {
		var pkg struct {
			ImportPath string
			Imports    []string
		}
		if err := dec.Decode(&pkg); err != nil {
			t.Fatal(err)
		}
		rel := strings.TrimPrefix(pkg.ImportPath, mod)
		rel = strings.TrimPrefix(rel, "/")
		srcLayer, ok := layer[rel]
		if !ok {
			t.Errorf("unclassified package %q: assign it a layer in arch_test.go", pkg.ImportPath)
			continue
		}
		for _, imp := range pkg.Imports {
			if strings.Contains(imp, "/internal/") {
				t.Errorf("%s imports internal package %s", pkg.ImportPath, imp)
			}
			if !strings.HasPrefix(imp, mod) {
				continue
			}
			depRel := strings.TrimPrefix(imp, mod)
			depRel = strings.TrimPrefix(depRel, "/")
			depLayer, ok := layer[depRel]
			if !ok {
				t.Errorf("unclassified dependency %q imported by %s", imp, pkg.ImportPath)
				continue
			}
			if depLayer > srcLayer {
				t.Errorf("layer violation: %s (L%d) imports %s (L%d)", pkg.ImportPath, srcLayer, imp, depLayer)
			}
		}
	}

	// Verify zero COBO_* env vars and zero Han UI literals outside i18n/.
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(raw)
		if strings.Contains(src, "COBO_") {
			t.Errorf("%s contains host-specific COBO_* env reference", path)
		}
		if strings.HasPrefix(filepath.ToSlash(path), "i18n/") {
			return nil
		}
		for _, r := range src {
			if unicode.Is(unicode.Han, r) {
				t.Errorf("%s contains hardcoded Han rune %q outside pkg/tui/i18n/", path, r)
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
