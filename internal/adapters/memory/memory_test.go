package memory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
)

func TestMemoryStoreLifecycleAndIndex(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	st := NewStore(home, ws, "run_test_123")
	tool := st.Tool()

	if idx := st.BuildIndex(4096); idx != "" {
		t.Fatalf("expected empty index, got %q", idx)
	}

	if _, err := tool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"action":"upsert","scope":"global","content":"Prefer concise Chinese replies."}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"action":"upsert","scope":"project","file":"testing","content":"Run make test before release."}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"action":"upsert","scope":"project","append":true,"content":"Use modernc.org/sqlite."}`),
	}); err != nil {
		t.Fatal(err)
	}

	idx := st.BuildIndex(4096)
	for _, want := range []string{"Prefer concise Chinese replies", "Use modernc.org/sqlite", "run: run_test_123", "testing.md"} {
		if !strings.Contains(idx, want) {
			t.Fatalf("index missing %q:\n%s", want, idx)
		}
	}

	res, err := tool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"action":"read","scope":"project","file":"testing.md"}`),
	})
	if err != nil || !strings.Contains(res.Text, "make test") {
		t.Fatalf("read topic failed: %q %v", res.Text, err)
	}

	if _, err := tool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"action":"delete","scope":"project","file":"testing.md"}`),
	}); err != nil {
		t.Fatal(err)
	}
	res, err = tool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"action":"read","scope":"project","file":"testing.md"}`),
	})
	if err != nil || !strings.Contains(res.Text, "does not exist") {
		t.Fatalf("expected missing after delete, got %q %v", res.Text, err)
	}
}
