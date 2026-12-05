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
}
