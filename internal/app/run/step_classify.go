package run

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
)

const (
	maxLedgerFiles  = 24
	maxLedgerChecks = 8
)

var readOnlyPipeFilters = map[string]bool{
	"tail": true, "head": true, "grep": true, "egrep": true, "fgrep": true,
	"rg": true, "wc": true, "cut": true, "sort": true, "uniq": true,
	"cat": true, "tr": true, "awk": true, "tee": true, "less": true, "more": true,
}

var readOnlyInspectCmds = map[string]bool{
	"ls": true, "ll": true, "find": true, "fd": true, "cat": true,
	"head": true, "tail": true, "less": true, "wc": true, "pwd": true,
	"which": true, "type": true, "command": true, "file": true, "stat": true,
	"tree": true, "du": true, "df": true, "grep": true, "rg": true, "ag": true,
	"uname": true, "env": true, "printenv": true, "echo": true, "printf": true,
}

var mutatingShellCmds = map[string]bool{
	"rm": true, "mv": true, "cp": true, "mkdir": true, "rmdir": true,
	"touch": true, "chmod": true, "chown": true, "ln": true, "dd": true,
	"patch": true, "install": true, "truncate": true,
}

func isFilterSegment(seg []string) bool {
	if len(seg) == 0 {
		return false
	}
	prog := filepath.Base(seg[0])
	if prog == "sed" {
		return !slices.Contains(seg[1:], "-i") && !slices.ContainsFunc(seg[1:], func(a string) bool {
			return strings.HasPrefix(a, "-i")
		})
	}
	if prog == "tee" {
		// tee writing to a file mutates state; treat bare tee or /dev/null as filter.
		return len(seg) == 1
	}
	return readOnlyPipeFilters[prog]
}

func hasRedirection(raw string) bool {
	inSing, inDoub, esc := false, false, false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if esc {
			esc = false
			continue
		}
		if c == '\\' && !inSing {
			esc = true
			continue
		}
		if c == '\'' && !inDoub {
			inSing = !inSing
			continue
		}
		if c == '"' && !inSing {
			inDoub = !inDoub
			continue
		}
		if !inSing && !inDoub && c == '>' {
			// Ignore 2>&1 stderr-to-stdout merge.
			if i+2 < len(raw) && raw[i+1] == '&' && (raw[i+2] == '1' || raw[i+2] == '2') {
				continue
			}
			return true
		}
	}
	return false
}

func hasTopLevelPipe(raw string) bool {
	inSing, inDoub, esc := false, false, false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if esc {
			esc = false
			continue
		}
		if c == '\\' && !inSing {
			esc = true
			continue
		}
		if c == '\'' && !inDoub {
			inSing = !inSing
			continue
		}
		if c == '"' && !inSing {
			inDoub = !inDoub
			continue
		}
		if !inSing && !inDoub && c == '|' {
			if (i+1 < len(raw) && raw[i+1] == '|') || (i > 0 && raw[i-1] == '|') {
				continue
			}
			return true
		}
	}
	return false
}

func classifySegment(seg []string) agent.StepInfo {
	if len(seg) == 0 {
		return agent.StepInfo{Kind: agent.StepOther, Label: "other"}
	}
	prog := filepath.Base(seg[0])
	sub := ""
	if len(seg) > 1 {
		sub = seg[1]
	}
	switch prog {
	case "go":
		switch sub {
		case "test":
			return agent.StepInfo{Kind: agent.StepCheck, Family: "go:test", Label: "test"}
		case "vet":
			return agent.StepInfo{Kind: agent.StepCheck, Family: "go:vet", Label: "lint_vet"}
		case "build":
			return agent.StepInfo{Kind: agent.StepCheck, Family: "go:build", Label: "build"}
		case "tool":
			if len(seg) > 2 && seg[2] == "cover" {
				return agent.StepInfo{Kind: agent.StepCheck, Family: "go:test", Label: "test"}
			}
			return agent.StepInfo{Kind: agent.StepOther, Label: "other"}
		case "fmt":
			return agent.StepInfo{Kind: agent.StepWrite, Label: "format"}
		case "version", "env", "list", "doc":
			return agent.StepInfo{Kind: agent.StepRead, Label: "inspect"}
		}
	case "gofmt":
		if slices.Contains(seg[1:], "-w") {
			return agent.StepInfo{Kind: agent.StepWrite, Label: "format"}
		}
		return agent.StepInfo{Kind: agent.StepCheck, Family: "go:fmt", Label: "format"}
	case "pytest":
		return agent.StepInfo{Kind: agent.StepCheck, Family: "python:test", Label: "test"}
	case "python", "python3":
		if len(seg) > 2 && seg[1] == "-m" {
			switch seg[2] {
			case "pytest", "unittest":
				return agent.StepInfo{Kind: agent.StepCheck, Family: "python:test", Label: "test"}
			case "mypy", "flake8", "ruff":
				return agent.StepInfo{Kind: agent.StepCheck, Family: "python:lint", Label: "lint_vet"}
			}
		}
	case "node":
		if slices.Contains(seg[1:], "--test") {
			return agent.StepInfo{Kind: agent.StepCheck, Family: "node:test", Label: "test"}
		}
		if slices.Contains(seg[1:], "--check") {
			return agent.StepInfo{Kind: agent.StepCheck, Family: "node:check", Label: "lint_vet"}
		}
	case "vitest", "jest", "mocha", "ava":
		return agent.StepInfo{Kind: agent.StepCheck, Family: prog + ":test", Label: "test"}
	case "npm", "pnpm", "yarn", "bun", "make", "just":
		if sub == "run" && len(seg) > 2 {
			sub = seg[2]
		}
		switch sub {
		case "test", "t":
			return agent.StepInfo{Kind: agent.StepCheck, Family: prog + ":test", Label: "test"}
		case "lint", "check", "typecheck":
			return agent.StepInfo{Kind: agent.StepCheck, Family: prog + ":lint", Label: "lint_vet"}
		case "build":
			return agent.StepInfo{Kind: agent.StepCheck, Family: prog + ":build", Label: "build"}
		}
	case "cargo":
		switch sub {
		case "test":
			return agent.StepInfo{Kind: agent.StepCheck, Family: "cargo:test", Label: "test"}
		case "build", "check":
			return agent.StepInfo{Kind: agent.StepCheck, Family: "cargo:build", Label: "build"}
		case "clippy":
			return agent.StepInfo{Kind: agent.StepCheck, Family: "cargo:clippy", Label: "lint_vet"}
		case "fmt":
			if slices.Contains(seg[2:], "--check") {
				return agent.StepInfo{Kind: agent.StepCheck, Family: "cargo:fmt", Label: "format"}
			}
			return agent.StepInfo{Kind: agent.StepWrite, Label: "format"}
		}
	case "golangci-lint", "staticcheck", "eslint", "oxlint", "flake8", "mypy", "pyright":
		return agent.StepInfo{Kind: agent.StepCheck, Family: prog + ":lint", Label: "lint_vet"}
	case "ruff", "biome":
		if sub == "format" && !slices.Contains(seg[2:], "--check") {
			return agent.StepInfo{Kind: agent.StepWrite, Label: "format"}
		}
		return agent.StepInfo{Kind: agent.StepCheck, Family: prog + ":lint", Label: "lint_vet"}
	case "tsc":
		return agent.StepInfo{Kind: agent.StepCheck, Family: "ts:check", Label: "lint_vet"}
	case "git":
		switch sub {
		case "status", "diff", "log", "show", "branch", "rev-parse", "ls-files", "grep", "blame":
			return agent.StepInfo{Kind: agent.StepRead, Label: "git"}
		case "add", "commit", "checkout", "switch", "restore", "reset", "apply", "am", "merge", "rebase", "cherry-pick", "clean", "rm", "mv", "stash":
			return agent.StepInfo{Kind: agent.StepWrite, Label: "git"}
		}
	case "sed":
		if !isFilterSegment(seg) {
			return agent.StepInfo{Kind: agent.StepWrite, Label: "other"}
		}
		return agent.StepInfo{Kind: agent.StepRead, Label: "inspect"}
	}
	if mutatingShellCmds[prog] {
		return agent.StepInfo{Kind: agent.StepWrite, Label: "other"}
	}
	if readOnlyInspectCmds[prog] {
		return agent.StepInfo{Kind: agent.StepRead, Label: "inspect"}
	}
	return agent.StepInfo{Kind: agent.StepOther, Label: "other"}
}

// ClassifyShellCommand maps a shell command string to redacted StepInfo without
// exposing command text, file paths, or credentials.
func ClassifyShellCommand(raw string) agent.StepInfo {
	piped := hasTopLevelPipe(raw)
	redir := hasRedirection(raw)
	segs, _ := SplitShellCommands(raw)
	if len(segs) == 0 {
		return agent.StepInfo{Kind: agent.StepOther, Piped: piped, Label: "other"}
	}
	// Strip trailing pure filter segments when piped (e.g. `go test ./... | tail -n 20`).
	effective := segs
	if piped {
		for len(effective) > 1 && isFilterSegment(effective[len(effective)-1]) {
			effective = effective[:len(effective)-1]
		}
	}
	// Classify remaining segments; writes dominate, otherwise checks, then other, then read.
	var best agent.StepInfo
	hasRead := false
	hasOther := false
	for _, seg := range effective {
		if len(seg) > 0 && filepath.Base(seg[0]) == "cd" {
			continue
		}
		info := classifySegment(seg)
		switch info.Kind {
		case agent.StepWrite:
			info.Piped = piped
			return info
		case agent.StepCheck:
			best = info
		case agent.StepRead:
			if !hasRead && best.Kind == 0 {
				best = info
			}
			hasRead = true
		default:
			hasOther = true
		}
	}
	if redir && best.Kind != agent.StepCheck {
		return agent.StepInfo{Kind: agent.StepWrite, Piped: piped, Label: "other"}
	}
	if best.Kind == agent.StepCheck {
		if redir {
			// A command redirecting test output to a workspace file also mutates disk.
			return agent.StepInfo{Kind: agent.StepWrite, Family: best.Family, Piped: piped, Label: best.Label}
		}
		best.Piped = piped
		return best
	}
	if hasOther {
		return agent.StepInfo{Kind: agent.StepOther, Piped: piped, Label: "other"}
	}
	if best.Label == "" {
		best.Label = "other"
	}
	best.Piped = piped
	return best
}

// ClassifyStep maps any Cobo tool call and outcome into redacted StepInfo.
func ClassifyStep(call agent.Call, _ agent.Result) agent.StepInfo {
	switch call.Name {
	case "read_file", "list_files", "glob", "search", "git_diff", "lsp",
		"read_skill", "session_search", "search_tools", "read_terminal", "todo":
		return agent.StepInfo{Kind: agent.StepRead, Label: call.Name}
	case "edit_file", "write_file", "apply_patch", "skill_manage":
		return agent.StepInfo{Kind: agent.StepWrite, Label: call.Name}
	case "shell":
		var a struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(call.Args, &a) != nil {
			return agent.StepInfo{Kind: agent.StepOther, Label: "other"}
		}
		return ClassifyShellCommand(a.Command)
	default:
		return agent.StepInfo{Kind: agent.StepOther, Label: "other"}
	}
}

func appendLRU(items []string, val string, limit int) []string {
	val = strings.TrimSpace(val)
	if val == "" || strings.HasPrefix(val, "@spill/") || filepath.IsAbs(val) {
		return items
	}
	val = filepath.ToSlash(filepath.Clean(val))
	if val == "." || strings.HasPrefix(val, "../") {
		return items
	}
	if idx := slices.Index(items, val); idx >= 0 {
		items = slices.Delete(items, idx, idx+1)
	}
	items = append(items, val)
	if len(items) > limit {
		items = items[len(items)-limit:]
	}
	return items
}

func markChecksStale(checks []agent.CheckRecord) {
	for i := range checks {
		checks[i].Stale = true
	}
}

func upsertCheck(checks []agent.CheckRecord, family string, passed bool) []agent.CheckRecord {
	if family == "" {
		return checks
	}
	for i, c := range checks {
		if c.Family == family {
			checks = slices.Delete(checks, i, i+1)
			break
		}
	}
	checks = append(checks, agent.CheckRecord{Family: family, Passed: passed, Stale: false})
	if len(checks) > maxLedgerChecks {
		checks = checks[len(checks)-maxLedgerChecks:]
	}
	return checks
}

// UpdateWorkLedger deterministically updates the structured Checkpoint.Ledger
// from entries being compacted, tracking read/modified paths and redacted check
// family outcomes without LLM involvement or raw secrets.
func UpdateWorkLedger(prev *agent.WorkLedger, compacted []agent.Entry) *agent.WorkLedger {
	ledger := prev.Clone()
	if ledger == nil {
		ledger = &agent.WorkLedger{}
	}
	results := make(map[string]agent.Message)
	for _, e := range compacted {
		if e.Role == "tool" && e.CallID != "" {
			results[e.CallID] = e.Message
		}
	}
	for _, e := range compacted {
		if e.Role != "assistant" {
			continue
		}
		for _, c := range e.Calls {
			resMsg, ok := results[c.ID]
			if !ok {
				continue
			}
			switch c.Name {
			case "read_file":
				if resMsg.Failed {
					continue
				}
				var a struct {
					Path string `json:"path"`
				}
				if json.Unmarshal(c.Args, &a) == nil {
					ledger.Read = appendLRU(ledger.Read, a.Path, maxLedgerFiles)
				}
			case "edit_file", "write_file":
				if resMsg.Failed {
					continue
				}
				var a struct {
					Path string `json:"path"`
				}
				if json.Unmarshal(c.Args, &a) == nil {
					ledger.Read = appendLRU(ledger.Read, a.Path, maxLedgerFiles)
					ledger.Modified = appendLRU(ledger.Modified, a.Path, maxLedgerFiles)
				}
				markChecksStale(ledger.Checks)
			case "apply_patch":
				if resMsg.Failed {
					continue
				}
				var a struct {
					Files []struct {
						Path     string `json:"path"`
						RenameTo string `json:"renameTo"`
					} `json:"files"`
					Patch string `json:"patch"`
				}
				if json.Unmarshal(c.Args, &a) == nil {
					for _, f := range a.Files {
						ledger.Modified = appendLRU(ledger.Modified, f.Path, maxLedgerFiles)
						ledger.Modified = appendLRU(ledger.Modified, f.RenameTo, maxLedgerFiles)
					}
					for _, line := range strings.Split(a.Patch, "\n") {
						for _, pfx := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "} {
							if strings.HasPrefix(line, pfx) {
								ledger.Modified = appendLRU(ledger.Modified, strings.TrimPrefix(line, pfx), maxLedgerFiles)
							}
						}
					}
				}
				markChecksStale(ledger.Checks)
			case "shell":
				var a struct {
					Command string `json:"command"`
				}
				if json.Unmarshal(c.Args, &a) != nil {
					continue
				}
				info := ClassifyShellCommand(a.Command)
				switch info.Kind {
				case agent.StepCheck:
					ledger.Checks = upsertCheck(ledger.Checks, info.Family, !resMsg.Failed)
				case agent.StepWrite:
					if !resMsg.Failed {
						markChecksStale(ledger.Checks)
					}
				case agent.StepOther:
					if !resMsg.Failed {
						markChecksStale(ledger.Checks)
					}
				}
			}
		}
	}
	if ledger.IsEmpty() {
		return nil
	}
	return ledger
}
