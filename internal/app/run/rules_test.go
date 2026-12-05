package run

import (
	"encoding/json"
	"testing"

	"cobo.local/agent/internal/agent"
)

func TestSuggestedRuleAndMatchesRule(t *testing.T) {
	gitStatus := json.RawMessage(`{"program":"git","args":["status","--short"]}`)
	if got := SuggestedRule("run_command", gitStatus); got != "run_command:git status" {
		t.Fatalf("SuggestedRule(git status) = %q", got)
	}
	goTest := json.RawMessage(`{"program":"/usr/local/go/bin/go","args":["test","./..."]}`)
	if got := SuggestedRule("run_command", goTest); got != "run_command:go test" {
		t.Fatalf("SuggestedRule(go test) = %q", got)
	}
	shCmd := json.RawMessage(`{"program":"sh","args":["-c","rm -rf foo"]}`)
	if got := SuggestedRule("run_command", shCmd); got != "run_command" {
		t.Fatalf("SuggestedRule(sh -c) = %q, want run_command", got)
	}
	if got := SuggestedRule("edit_file", json.RawMessage(`{"path":"a.go"}`)); got != "edit_file" {
		t.Fatalf("SuggestedRule(edit_file) = %q", got)
	}

	checkGitStatus := agent.Check{
		Call: agent.Call{Name: "run_command", Args: gitStatus},
		Spec: agent.Spec{Name: "run_command", Effect: agent.External},
	}
	checkGitPush := agent.Check{
		Call: agent.Call{Name: "run_command", Args: json.RawMessage(`{"program":"git","args":["push","origin","main"]}`)},
		Spec: agent.Spec{Name: "run_command", Effect: agent.External},
	}
	if !MatchesRule("run_command:git status", checkGitStatus) {
		t.Fatal("expected run_command:git status to match git status --short")
	}
	if MatchesRule("run_command:git status", checkGitPush) {
		t.Fatal("run_command:git status must not match git push")
	}
	if !MatchesRule("run_command:go test", agent.Check{Call: agent.Call{Name: "run_command", Args: goTest}}) {
		t.Fatal("expected basename matching for /usr/local/go/bin/go test")
	}
	if !MatchesRule("external", checkGitStatus) {
		t.Fatal("expected external effect rule to match")
	}

	mcpCheck := agent.Check{
		Call: agent.Call{Name: "mcp_github_create_issue_12ab34cd"},
		Spec: agent.Spec{Name: "mcp_github_create_issue_12ab34cd", Effect: agent.External},
	}
	if got := SuggestedRule(mcpCheck.Call.Name, nil); got != "mcp:github:create_issue" {
		t.Fatalf("SuggestedRule(mcp) = %q", got)
	}
	if !MatchesRule("mcp:github", mcpCheck) || !MatchesRule("mcp:github:create_issue", mcpCheck) {
		t.Fatal("expected mcp:github and mcp:github:create_issue to match")
	}
	if MatchesRule("mcp:github:list_issues", mcpCheck) || MatchesRule("mcp:linear", mcpCheck) {
		t.Fatal("mcp rule matched wrong server/tool")
	}

	extCheck := agent.Check{
		Call: agent.Call{Name: "ext_local-notes_search_notes"},
		Spec: agent.Spec{Name: "ext_local-notes_search_notes", Effect: agent.ReadOnly},
	}
	if got := SuggestedRule(extCheck.Call.Name, nil); got != "ext:local-notes:search_notes" {
		t.Fatalf("SuggestedRule(ext) = %q", got)
	}
	if !MatchesRule("ext:local-notes", extCheck) || !MatchesRule("ext:local-notes:search_notes", extCheck) {
		t.Fatal("expected ext:local-notes rules to match")
	}
	if MatchesRule("ext:local-notes:append_note", extCheck) {
		t.Fatal("ext rule matched wrong tool")
	}
}
