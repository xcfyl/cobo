package run

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app/model"
)

const (
	ScopeAllowOnce    = "allow_once"
	ScopeAllowSession = "allow_session"
	ScopeAllowAlways  = "allow_always"
	ScopeDeny         = "deny"
)

type ApprovalAnswer struct {
	Approve bool   `json:"approve"`
	Scope   string `json:"scope,omitempty"`
	Rule    string `json:"rule,omitempty"`
	Note    string `json:"note,omitempty"`
}

func NormalizeApprovalAnswer(ans ApprovalAnswer) (ApprovalAnswer, error) {
	ans.Scope = strings.TrimSpace(ans.Scope)
	ans.Rule = strings.TrimSpace(ans.Rule)
	ans.Note = strings.TrimSpace(ans.Note)
	if len(ans.Note) > 10000 {
		return ans, model.InputError("approval note is too long")
	}
	if len(ans.Rule) > 256 {
		return ans, model.InputError("approval rule is too long")
	}
	if ans.Scope == "" {
		if ans.Approve {
			ans.Scope = ScopeAllowOnce
		} else {
			ans.Scope = ScopeDeny
		}
	}
	switch ans.Scope {
	case ScopeAllowOnce, ScopeAllowSession, ScopeAllowAlways:
		ans.Approve = true
	case ScopeDeny:
		ans.Approve = false
	default:
		return ans, model.InputError("select a supported approval scope (allow_once, allow_session, allow_always, deny)")
	}
	return ans, nil
}

var shellLikePrograms = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true,
	"python": true, "python3": true, "node": true, "ruby": true, "perl": true, "env": true,
}

// SuggestedRule derives a safe default rule string for remembering an approval
// decision (either a tool name such as "edit_file" or a command prefix such as
// "run_command:git status"). Shell wrappers fall back to "run_command" so they
// never silently generalize to arbitrary scripts.
func SuggestedRule(tool string, args json.RawMessage) string {
	if tool != "run_command" && tool != "start_terminal" {
		return tool
	}
	var parsed struct {
		Program string   `json:"program"`
		Args    []string `json:"args"`
	}
	if err := json.Unmarshal(args, &parsed); err != nil {
		return tool
	}
	prog := filepath.Base(strings.TrimSpace(parsed.Program))
	if prog == "" || prog == "." || prog == "/" || strings.ContainsAny(prog, " \t\n\r") {
		return tool
	}
	if shellLikePrograms[prog] {
		return tool
	}
	if len(parsed.Args) > 0 {
		sub := strings.TrimSpace(parsed.Args[0])
		if sub != "" && !strings.HasPrefix(sub, "-") && !strings.ContainsAny(sub, " \t\n\r/") {
			return tool + ":" + prog + " " + sub
		}
	}
	return tool + ":" + prog
}

// MatchesRule reports whether rule matches the tool call in ch.
// Supported forms:
//   - tool name (e.g. "edit_file", "run_command", "start_terminal")
//   - effect class ("writes", "external")
//   - command prefix ("run_command:<program> ..." or "start_terminal:<program> ...")
func MatchesRule(rule string, ch agent.Check) bool {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return false
	}
	for _, cmdTool := range []string{"run_command", "start_terminal"} {
		if prefix, ok := strings.CutPrefix(rule, cmdTool+":"); ok {
			if ch.Call.Name != cmdTool {
				return false
			}
			tokens := strings.Fields(prefix)
			if len(tokens) == 0 {
				return false
			}
			var parsed struct {
				Program string   `json:"program"`
				Args    []string `json:"args"`
			}
			if err := json.Unmarshal(ch.Call.Args, &parsed); err != nil {
				return false
			}
			prog := strings.TrimSpace(parsed.Program)
			if prog != tokens[0] && filepath.Base(prog) != tokens[0] {
				return false
			}
			if len(parsed.Args) < len(tokens)-1 {
				return false
			}
			for i, want := range tokens[1:] {
				if parsed.Args[i] != want {
					return false
				}
			}
			return true
		}
	}
	switch strings.ToLower(rule) {
	case "writes":
		return ch.Spec.Effect == agent.Writes
	case "external":
		return ch.Spec.Effect == agent.External
	default:
		return rule == ch.Call.Name
	}
}

func matchesAny(rules []string, ch agent.Check) bool {
	for _, rule := range rules {
		if MatchesRule(rule, ch) {
			return true
		}
	}
	return false
}
