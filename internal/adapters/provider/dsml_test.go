package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

func TestRecoverDSMLCallsAllVariants(t *testing.T) {
	allowed := map[string]bool{
		"apply_patch": true,
		"edit_file":   true,
		"read_file":   true,
		"shell":       true,
	}

	// 1. Exact spaced-pipe variant observed from deepseek-flash in production.
	rawSpaced := `<| | DSML | | calls> <| | DSML | | invoke name="apply_patch"> <| | DSML | | parameter name="files" string="false">[{"path": "internal/tui/composer.go", "hunks": [{"old": "\t\tc.idx = len(c.hist) + 1\n\t}\n\tif c.idx > 1 {", "new": "\t\tc.idx = len(c.hist)\n\t}\n\tif c.idx > 1 {"}]}]</| | DSML | | parameter> </| | DSML | | invoke> </| | DSML | | calls>`
	clean, calls := recoverDSMLCalls(rawSpaced, allowed)
	if clean != "" {
		t.Fatalf("expected empty clean text after stripping DSML block, got %q", clean)
	}
	if len(calls) != 1 || calls[0].Name != "apply_patch" {
		t.Fatalf("expected 1 apply_patch call, got %+v", calls)
	}
	var parsed struct {
		Files []struct {
			Path  string `json:"path"`
			Hunks []struct {
				Old string `json:"old"`
				New string `json:"new"`
			} `json:"hunks"`
		} `json:"files"`
	}
	if err := json.Unmarshal(calls[0].Args, &parsed); err != nil {
		t.Fatalf("recovered args not valid JSON: %v (raw=%s)", err, string(calls[0].Args))
	}
	if len(parsed.Files) != 1 || parsed.Files[0].Path != "internal/tui/composer.go" || len(parsed.Files[0].Hunks) != 1 {
		t.Fatalf("unexpected parsed apply_patch args: %+v", parsed)
	}

	// 2. Fullwidth U+FF5C pipe variant with leading prose and multiple typed parameters.
	rawFullwidth := "Fixing the bug now.\n<｜DSML｜function_calls>\n<｜DSML｜invoke name=\"edit_file\">\n<｜DSML｜parameter name=\"path\" string=\"true\">pkg/a.go</｜DSML｜parameter>\n<｜DSML｜parameter name=\"replaceAll\" string=\"false\">true</｜DSML｜parameter>\n<｜DSML｜parameter name=\"old\" string=\"true\">a := 1</｜DSML｜parameter>\n<｜DSML｜parameter name=\"new\" string=\"true\">a := 2</｜DSML｜parameter>\n</｜DSML｜invoke>\n<｜DSML｜invoke name=\"shell\">\n<｜DSML｜parameter name=\"command\" string=\"true\">go test ./pkg/...</｜DSML｜parameter>\n</｜DSML｜invoke>\n</｜DSML｜function_calls>"
	clean2, calls2 := recoverDSMLCalls(rawFullwidth, allowed)
	if clean2 != "Fixing the bug now." {
		t.Fatalf("expected prose preserved, got %q", clean2)
	}
	if len(calls2) != 2 || calls2[0].Name != "edit_file" || calls2[1].Name != "shell" {
		t.Fatalf("expected 2 parallel recovered calls, got %+v", calls2)
	}
	if calls2[0].ID == calls2[1].ID || calls2[0].ID == calls[0].ID {
		t.Fatalf("expected collision-free unique call IDs, got %q %q %q", calls[0].ID, calls2[0].ID, calls2[1].ID)
	}
	var editObj map[string]any
	if err := json.Unmarshal(calls2[0].Args, &editObj); err != nil {
		t.Fatalf("edit_file args invalid JSON: %v", err)
	}
	if editObj["path"] != "pkg/a.go" || editObj["replaceAll"] != true {
		t.Fatalf("unexpected edit_file params: %+v", editObj)
	}

	// 3. Bare invoke without outer calls wrapper.
	rawBare := `<|DSML|invoke name="read_file"><|DSML|parameter name="path" string="true">README.md</|DSML|parameter></|DSML|invoke>`
	clean3, calls3 := recoverDSMLCalls(rawBare, allowed)
	if clean3 != "" || len(calls3) != 1 || calls3[0].Name != "read_file" {
		t.Fatalf("expected bare DSML invoke recovered, got clean=%q calls=%+v", clean3, calls3)
	}

	// 3b. DeepSeek V4 <｜DSML｜tool_calls> wrapper variant.
	rawToolCalls := "Checking status.\n<｜DSML｜tool_calls><｜DSML｜invoke name=\"shell\"><｜DSML｜parameter name=\"command\" string=\"true\">git status</｜DSML｜parameter></｜DSML｜invoke></｜DSML｜tool_calls>"
	clean3b, calls3b := recoverDSMLCalls(rawToolCalls, allowed)
	if clean3b != "Checking status." || len(calls3b) != 1 || calls3b[0].Name != "shell" {
		t.Fatalf("expected DSML tool_calls wrapper cleanly stripped and recovered, got clean=%q calls=%+v", clean3b, calls3b)
	}

	// 4. Safety: DSML inside Markdown fenced code block MUST NOT be misparsed as a live tool call.
	fenced := "Here is an example of leaked markup:\n```xml\n" + rawSpaced + "\n```\nEnd of example."
	clean4, calls4 := recoverDSMLCalls(fenced, allowed)
	if len(calls4) != 0 || clean4 != fenced {
		t.Fatalf("DSML inside fenced code block must never be executed: clean=%q calls=%+v", clean4, calls4)
	}

	// 5. Safety: unknown tool not in active catalog MUST NOT be recovered.
	unknown := `<|DSML|function_calls><|DSML|invoke name="nonexistent_tool"><|DSML|parameter name="x" string="true">1</|DSML|parameter></|DSML|invoke></|DSML|function_calls>`
	clean5, calls5 := recoverDSMLCalls(unknown, allowed)
	if len(calls5) != 0 || clean5 != unknown {
		t.Fatalf("unknown DSML tool must be ignored: clean=%q calls=%+v", clean5, calls5)
	}
}

func TestChatGenerateRecoversStreamedDSMLWithoutFlashingMarkup(t *testing.T) {
	chunks := []string{
		"Applying fix now.\n",
		"<| ",
		"| DS",
		"ML | | calls> <| | DSML | | invoke name=\"apply_patch\">",
		` <| | DSML | | parameter name="files" string="false">[{"path":"internal/tui/composer.go","hunks":[{"old":"a","new":"b"}]}]</| | DSML | | parameter>`,
		" </| | DSML | | invoke> </| | DSML | | calls>",
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for _, ch := range chunks {
			payload, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{
					{"index": 0, "delta": map[string]any{"content": ch}},
				},
			})
			fmt.Fprintf(w, "data: %s\n\n", payload)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	factory := New()
	m, err := factory.New(appmodel.Profile{
		Protocol: "chat-completions",
		URL:      srv.URL,
		Model:    "deepseek-flash",
		Output:   4096,
	}, "test-key")
	if err != nil {
		t.Fatal(err)
	}

	var streamed strings.Builder
	specs := []agent.Spec{{Name: "apply_patch", Schema: json.RawMessage(`{"type":"object"}`)}}
	reply, err := m.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "fix"}}, specs, func(f agent.Fragment) {
		if !f.Reasoning {
			streamed.WriteString(f.Text)
		}
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if strings.Contains(streamed.String(), "DSML") || strings.Contains(streamed.String(), "<|") {
		t.Fatalf("stream filter leaked DSML markup to live delta: %q", streamed.String())
	}
	if strings.TrimSpace(streamed.String()) != "Applying fix now." {
		t.Fatalf("expected normal prose streamed cleanly, got %q", streamed.String())
	}
	if reply.Text != "Applying fix now." {
		t.Fatalf("expected reply.Text stripped of DSML, got %q", reply.Text)
	}
	if len(reply.Calls) != 1 || reply.Calls[0].Name != "apply_patch" {
		t.Fatalf("expected 1 recovered apply_patch tool call, got %+v", reply.Calls)
	}
}

func TestDSMLStreamFilterPassesNormalAnglesAndFences(t *testing.T) {
	var out strings.Builder
	f := newDSMLStreamFilter(func(fr agent.Fragment) {
		out.WriteString(fr.Text)
	})
	input := "Check if a < b and <div>ok</div>.\n```xml\n<| | DSML | | calls><| | DSML | | invoke name=\"x\"></| | DSML | | invoke></| | DSML | | calls>\n```\nDone <"
	// Feed byte-by-byte to stress all boundary splits.
	for i := 0; i < len(input); i++ {
		f.Push(agent.Fragment{Text: input[i : i+1]})
	}
	f.Flush()
	if out.String() != input {
		t.Fatalf("stream filter altered normal/fenced text:\ngot:  %q\nwant: %q", out.String(), input)
	}
}
