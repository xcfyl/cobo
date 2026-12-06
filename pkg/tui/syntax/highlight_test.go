package syntax

import (
	"strings"
	"testing"

	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/text"
	"cobo.local/agent/pkg/tui/theme"
)

func findKind(toks []Token, substr string) (Kind, bool) {
	for _, tk := range toks {
		if tk.Text == substr || strings.Contains(tk.Text, substr) {
			return tk.Kind, true
		}
	}
	return KindPlain, false
}

func TestTokenizeGo(t *testing.T) {
	src := `func render(n int) string { return "ok" } // fast`
	toks := Tokenize(src, "go")
	if k, ok := findKind(toks, "func"); !ok || k != KindKeyword {
		t.Fatalf("expected func keyword, got %v %v", k, ok)
	}
	if k, ok := findKind(toks, "int"); !ok || k != KindType {
		t.Fatalf("expected int type, got %v %v", k, ok)
	}
	if k, ok := findKind(toks, `"ok"`); !ok || k != KindString {
		t.Fatalf("expected string literal, got %v %v", k, ok)
	}
	if k, ok := findKind(toks, "// fast"); !ok || k != KindComment {
		t.Fatalf("expected comment, got %v %v", k, ok)
	}
}

func TestTokenizeJSONAndYAML(t *testing.T) {
	jt := Tokenize(`  "model": "sonnet", "temp": 0.2`, "json")
	if k, ok := findKind(jt, `"model"`); !ok || k != KindKey {
		t.Fatalf("expected JSON key, got %v %v", k, ok)
	}
	if k, ok := findKind(jt, `"sonnet"`); !ok || k != KindString {
		t.Fatalf("expected JSON string, got %v %v", k, ok)
	}
	if k, ok := findKind(jt, "0.2"); !ok || k != KindNumber {
		t.Fatalf("expected JSON number, got %v %v", k, ok)
	}

	yt := Tokenize(`timeout_ms: 450 # comment`, "yaml")
	if k, ok := findKind(yt, "timeout_ms"); !ok || k != KindKey {
		t.Fatalf("expected YAML key, got %v %v", k, ok)
	}
	if k, ok := findKind(yt, "# comment"); !ok || k != KindComment {
		t.Fatalf("expected YAML hash comment, got %v %v", k, ok)
	}
}

func TestTokenizePythonSQLAndDiff(t *testing.T) {
	pt := Tokenize(`def fib(n): # calc`, "python")
	if k, _ := findKind(pt, "def"); k != KindKeyword {
		t.Fatalf("python def got %v", k)
	}
	if k, _ := findKind(pt, "# calc"); k != KindComment {
		t.Fatalf("python comment got %v", k)
	}

	st := Tokenize(`SELECT id FROM runs -- latest`, "sql")
	if k, _ := findKind(st, "SELECT"); k != KindKeyword {
		t.Fatalf("sql SELECT got %v", k)
	}
	if k, _ := findKind(st, "-- latest"); k != KindComment {
		t.Fatalf("sql comment got %v", k)
	}

	if k := Tokenize("@@ -1,3 +1,4 @@", "diff")[0].Kind; k != KindDiffHunk {
		t.Fatalf("diff hunk got %v", k)
	}
	if k := Tokenize("+added", "patch")[0].Kind; k != KindDiffAdd {
		t.Fatalf("diff add got %v", k)
	}
	if k := Tokenize("-removed", "diff")[0].Kind; k != KindDiffDel {
		t.Fatalf("diff del got %v", k)
	}
	if k := Tokenize("+++ b/x.go", "diff")[0].Kind; k != KindPlain {
		t.Fatalf("diff header +++ should be plain, got %v", k)
	}
}

func TestPaintLineRoundTrip(t *testing.T) {
	pool := text.NewGraphemePool()
	buf := buffer.New(40, 2, pool)
	th := theme.Default(false)
	n := PaintLine(buf, 0, 0, 40, `return 42 // 注释`, "go", th)
	if n == 0 {
		t.Fatal("expected non-zero columns painted")
	}
	line := strings.TrimRight(buf.PlainLines()[0], " ")
	if line != `return 42 // 注释` {
		t.Fatalf("got %q", line)
	}
}
