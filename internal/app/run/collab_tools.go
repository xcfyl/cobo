package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
)

type todoTool struct {
	s *Service
	r Run
}

func (t todoTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "todo",
		Description: "Update the structured task checklist for this session so progress stays visible to the user and survives context compaction. Always send the full ordered list.",
		Schema: json.RawMessage(`{
			"type":"object",
			"properties":{
				"items":{
					"type":"array",
					"maxItems":20,
					"items":{
						"type":"object",
						"properties":{
							"id":{"type":"string"},
							"content":{"type":"string"},
							"status":{"type":"string","enum":["pending","in_progress","completed","cancelled"]}
						},
						"required":["content","status"],
						"additionalProperties":false
					}
				}
			},
			"required":["items"],
			"additionalProperties":false
		}`),
		Effect: agent.ReadOnly,
	}
}

func (t todoTool) Run(_ context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Items []TodoItem `json:"items"`
	}
	dec := json.NewDecoder(bytes.NewReader(inv.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	clean := make([]TodoItem, 0, len(args.Items))
	for i, it := range args.Items {
		c := strings.TrimSpace(it.Content)
		if c == "" {
			continue
		}
		switch it.Status {
		case "pending", "in_progress", "completed", "cancelled":
		default:
			return agent.Result{Status: agent.Invalid}, fmt.Errorf("invalid todo status %q", it.Status)
		}
		id := strings.TrimSpace(it.ID)
		if id == "" {
			id = fmt.Sprintf("%d", i+1)
		}
		clean = append(clean, TodoItem{ID: id, Content: c, Status: it.Status})
	}
	if err := t.s.sessionTools.SaveTodos(t.r, clean); err != nil {
		return agent.Result{Status: agent.Failed}, err
	}
	return agent.Result{Status: agent.Completed, Text: FormatTodos(clean)}, nil
}

// FormatTodos renders todos concisely for tool output and post-compaction re-injection.
func FormatTodos(items []TodoItem) string {
	if len(items) == 0 {
		return "Todo list cleared."
	}
	var b strings.Builder
	done := 0
	for _, it := range items {
		mark := "[ ]"
		switch it.Status {
		case "in_progress":
			mark = "[~]"
		case "completed":
			mark = "[x]"
			done++
		case "cancelled":
			mark = "[-]"
		}
		fmt.Fprintf(&b, "%s %s\n", mark, it.Content)
	}
	return fmt.Sprintf("Todo list (%d/%d completed):\n%s", done, len(items), strings.TrimRight(b.String(), "\n"))
}

type askUserTool struct{}

func (askUserTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "ask_user",
		Description: "Pause and ask the user 1–4 concise structured clarifying questions when requirements are genuinely ambiguous. Prefer multiple-choice options with a recommended option first.",
		Schema: json.RawMessage(`{
			"type":"object",
			"properties":{
				"questions":{
					"type":"array",
					"minItems":1,
					"maxItems":4,
					"items":{
						"type":"object",
						"properties":{
							"question":{"type":"string"},
							"options":{"type":"array","items":{"type":"string"},"minItems":2,"maxItems":6},
							"multiSelect":{"type":"boolean"},
							"allowCustom":{"type":"boolean"}
						},
						"required":["question","options"],
						"additionalProperties":false
					}
				}
			},
			"required":["questions"],
			"additionalProperties":false
		}`),
		Effect: agent.External,
	}
}

func (askUserTool) Run(_ context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Questions []struct {
			Question    string   `json:"question"`
			Options     []string `json:"options"`
			MultiSelect bool     `json:"multiSelect"`
			AllowCustom bool     `json:"allowCustom"`
		} `json:"questions"`
	}
	dec := json.NewDecoder(bytes.NewReader(inv.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	if len(args.Questions) == 0 {
		return agent.Result{Status: agent.Invalid}, errors.New("provide at least one question")
	}
	if inv.Answer == nil || !inv.Answer.Approve {
		return agent.Result{Status: agent.Denied, Text: "User did not answer the question."}, nil
	}
	note := strings.TrimSpace(inv.Answer.Note)
	if note == "" {
		return agent.Result{Status: agent.Completed, Text: "User confirmed with default/recommended option."}, nil
	}
	return agent.Result{Status: agent.Completed, Text: "User response:\n" + note}, nil
}

type sessionSearchTool struct {
	s         *Service
	workspace string
}

func (t sessionSearchTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "session_search",
		Description: "Full-text search across past Cobo conversation transcripts (SQLite FTS5 + CJK substring search) to recall prior decisions, commands, errors, or context.",
		Schema: json.RawMessage(`{
			"type":"object",
			"properties":{
				"query":{"type":"string","description":"Keywords, identifier, or phrase to search"},
				"allWorkspaces":{"type":"boolean","description":"Search across all workspaces instead of only the current workspace"},
				"limit":{"type":"integer","minimum":1,"maximum":30}
			},
			"required":["query"],
			"additionalProperties":false
		}`),
		Effect: agent.ReadOnly,
	}
}

func (t sessionSearchTool) Run(_ context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Query         string `json:"query"`
		AllWorkspaces bool   `json:"allWorkspaces"`
		Limit         int    `json:"limit"`
	}
	dec := json.NewDecoder(bytes.NewReader(inv.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	q := strings.TrimSpace(args.Query)
	if q == "" {
		return agent.Result{Status: agent.Invalid}, errors.New("provide a non-empty search query")
	}
	ws := t.workspace
	if args.AllWorkspaces {
		ws = ""
	}
	hits, err := t.s.sessionTools.SearchMessages(q, ws, args.Limit)
	if err != nil {
		return agent.Result{Status: agent.Failed}, err
	}
	if len(hits) == 0 {
		return agent.Result{Status: agent.Completed, Text: "No matching past session messages found."}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Found %d transcript hit(s) for %q:\n", len(hits), q)
	for i, h := range hits {
		fmt.Fprintf(&b, "%d. [%s | seq:%d | %s] %s\n   %s\n", i+1, h.SessionID, h.Seq, h.Role, h.SessionTitle, h.Snippet)
	}
	return agent.Result{Status: agent.Completed, Text: strings.TrimRight(b.String(), "\n")}, nil
}
