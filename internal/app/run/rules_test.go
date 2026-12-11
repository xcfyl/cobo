package run

import (
	"encoding/json"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
)

func TestSuggestedRuleAndMatchesRule(t *testing.T) {
	gitStatus := json.RawMessage(`{"command":"git status --short"}`)
	if got := SuggestedRule("shell", gitStatus); got != "shell:git status" {
		t.Fatalf("SuggestedRule(git status) = %q", got)
	}
	goTest := json.RawMessage(`{"command":"/usr/local/go/bin/go test ./..."}`)
	if got := SuggestedRule("shell", goTest); got != "shell:go test" {
		t.Fatalf("SuggestedRule(go test) = %q", got)
	}
	shCmd := json.RawMessage(`{"command":"sh -c 'rm -rf foo'"}`)
	if got := SuggestedRule("shell", shCmd); got != "shell" {
		t.Fatalf("SuggestedRule(sh -c) = %q, want shell", got)
	}
	compound := json.RawMessage(`{"command":"git status && rm -rf foo"}`)
	if got := SuggestedRule("shell", compound); got != "shell" {
		t.Fatalf("SuggestedRule(compound) = %q, want shell", got)
	}
	if got := SuggestedRule("edit_file", json.RawMessage(`{"path":"a.go"}`)); got != "edit_file" {
		t.Fatalf("SuggestedRule(edit_file) = %q", got)
	}

	checkGitStatus := agent.Check{
		Call: agent.Call{Name: "shell", Args: gitStatus},
		Spec: agent.Spec{Name: "shell", Effect: agent.External},
	}
	checkGitPush := agent.Check{
		Call: agent.Call{Name: "shell", Args: json.RawMessage(`{"command":"git push origin main"}`)},
		Spec: agent.Spec{Name: "shell", Effect: agent.External},
	}
	if !MatchesRule("shell:git status", checkGitStatus) {
		t.Fatal("expected shell:git status to match git status --short")
	}
	if MatchesRule("shell:git status", checkGitPush) {
		t.Fatal("shell:git status must not match git push")
	}
	if !MatchesRule("shell:go test", agent.Check{Call: agent.Call{Name: "shell", Args: goTest}}) {
		t.Fatal("expected basename matching for /usr/local/go/bin/go test")
	}
	if !MatchesRule("external", checkGitStatus) {
		t.Fatal("expected external effect rule to match")
	}

	// Strict compound allow-rule checks: every segment must be allowed and no dynamic syntax.
	safeCompound := agent.Check{Call: agent.Call{Name: "shell", Args: json.RawMessage(`{"command":"git status && go test ./..."}`)}}
	unsafeCompound := agent.Check{Call: agent.Call{Name: "shell", Args: compound}}
	subshell := agent.Check{Call: agent.Call{Name: "shell", Args: json.RawMessage(`{"command":"git status $(whoami)"}`)}}
	redir := agent.Check{Call: agent.Call{Name: "shell", Args: json.RawMessage(`{"command":"git status > /tmp/x"}`)}}
	allow := []string{"shell:git status", "shell:go test"}
	if !matchesAllow(allow, safeCompound) {
		t.Fatal("expected safe compound command to match allow list")
	}
	if matchesAllow(allow, unsafeCompound) {
		t.Fatal("unsafe compound command MUST NOT be auto-allowed")
	}
	if matchesAllow(allow, subshell) {
		t.Fatal("command substitution MUST NOT be auto-allowed")
	}
	if matchesAllow(allow, redir) {
		t.Fatal("redirection MUST NOT be auto-allowed")
	}
	// Deny rule hits ANY segment in compound command.
	if !matchesAny([]string{"shell:rm"}, unsafeCompound) {
		t.Fatal("expected deny rule shell:rm to hit second segment in compound command")
	}
	// Path-scoped file rule.
	envEdit := agent.Check{Call: agent.Call{Name: "edit_file", Args: json.RawMessage(`{"path":"config/.env"}`)}}
	if !MatchesRule("edit_file:.env", envEdit) {
		t.Fatal("expected edit_file:.env to match config/.env")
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

func TestApplyPatchUnifiedPathRulesAndStrictAllow(t *testing.T) {
	makePatch := func(text string) agent.Check {
		raw, err := json.Marshal(map[string]string{"patch": text})
		if err != nil {
			t.Fatal(err)
		}
		return agent.Check{
			Call: agent.Call{Name: "apply_patch", Args: raw},
			Spec: agent.Spec{Name: "apply_patch", Effect: agent.Writes},
		}
	}

	updateEnv := makePatch("*** Begin Patch\r\n*** Update File: config/.env\r\n@@\r\n-A=1\r\n+A=2\r\n*** End Patch\r\n")
	addSQL := makePatch("*** Begin Patch\n*** Add File: migrations/001.sql\n+DROP TABLE users;\n*** End Patch")
	deleteSecret := makePatch("*** Begin Patch\n*** Delete File: secrets/prod/key.pem\n*** End Patch")
	moveToEnv := makePatch("*** Begin Patch\n*** Update File: sample.txt\n*** Move to: ./.env\n@@\n-x\n+y\n*** End Patch")
	contextMention := makePatch("*** Begin Patch\n*** Update File: main.go\n@@\n *** Add File: .env\n-old\n+new\n*** End Patch")

	if !MatchesRule("apply_patch:.env", updateEnv) {
		t.Fatal("expected apply_patch:.env to catch *** Update File: config/.env (with CRLF)")
	}
	if !MatchesRule("apply_patch:*.sql", addSQL) {
		t.Fatal("expected apply_patch:*.sql to catch *** Add File")
	}
	if !MatchesRule("apply_patch:secrets/**", deleteSecret) {
		t.Fatal("expected apply_patch:secrets/** to catch nested *** Delete File")
	}
	if !MatchesRule("apply_patch:.env", moveToEnv) {
		t.Fatal("expected apply_patch:.env to catch *** Move to destination")
	}
	if MatchesRule("apply_patch:.env", contextMention) {
		t.Fatal("indented hunk context line must not false-positive as patch header")
	}

	// Strict allow rules require every touched path to match and a complete patch envelope.
	mixedPatch := makePatch("*** Begin Patch\n*** Update File: main.go\n@@\n-a\n+b\n*** Update File: .env\n@@\n-x\n+y\n*** End Patch")
	goAndMD := makePatch("*** Begin Patch\n*** Update File: main.go\n@@\n-a\n+b\n*** Add File: docs/guide.md\n+hi\n*** End Patch")
	malformedGo := makePatch("*** Update File: main.go\n@@\n-a\n+b")
	bothForms := agent.Check{
		Call: agent.Call{Name: "apply_patch", Args: json.RawMessage(`{"files":[{"path":"main.go"}],"patch":"*** Begin Patch\n*** Update File: .env\n*** End Patch"}`)},
		Spec: agent.Spec{Name: "apply_patch", Effect: agent.Writes},
	}

	if matchesAllow([]string{"apply_patch:*.go"}, mixedPatch) {
		t.Fatal("mixed multi-file patch touching .env MUST NOT be auto-allowed by apply_patch:*.go")
	}
	if !matchesAllow([]string{"apply_patch:*.go"}, contextMention) {
		t.Fatal("single Go patch should be allowed by apply_patch:*.go")
	}
	if !matchesAllow([]string{"apply_patch:*.go", "apply_patch:docs/**"}, goAndMD) {
		t.Fatal("multi-file patch covered by union of allow rules should pass")
	}
	if matchesAllow([]string{"apply_patch:*.go"}, malformedGo) {
		t.Fatal("malformed patch envelope must fail closed under strict allow")
	}
	if matchesAllow([]string{"apply_patch:*.go"}, bothForms) {
		t.Fatal("ambiguous files+patch payload must fail closed under strict allow")
	}
	if !MatchesRule("apply_patch:.env", bothForms) {
		t.Fatal("deny check must still inspect patch headers even when files[] is also present")
	}

	// Structured multi-file rename escaping allow pattern must be rejected.
	mixedFiles := agent.Check{
		Call: agent.Call{Name: "apply_patch", Args: json.RawMessage(`{"files":[{"path":"main.go","renameTo":".env"}]}`)},
		Spec: agent.Spec{Name: "apply_patch", Effect: agent.Writes},
	}
	if matchesAllow([]string{"apply_patch:*.go"}, mixedFiles) {
		t.Fatal("rename destination escaping allow glob MUST NOT be auto-allowed")
	}
}
