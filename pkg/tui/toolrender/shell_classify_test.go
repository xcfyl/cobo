package toolrender

import (
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/i18n"
)

func TestClassifyShellRealWorldCommands(t *testing.T) {
	cases := []struct {
		name     string
		cmd      string
		wantKind ShellKind
		wantVerb string
		coreSub  string
	}{
		{
			name:     "compound read-only recon with cd, echo banners, pipes",
			cmd:      `cd /Users/dql/cobo && echo "== go.mod =="; head -30 go.mod; echo "== git =="; git status 2>&1 | head -20`,
			wantKind: ShellRecon,
			wantVerb: "recon",
			coreSub:  "git status",
		},
		{
			name:     "recon with subshell variable capture",
			cmd:      `cd cobo && search_out=$(grep -rn "gallery" cmd/cobo-tui internal/cobotui 2>/dev/null | head -20); echo "$search_out"`,
			wantKind: ShellRecon,
			wantVerb: "recon",
			coreSub:  `grep -rn "gallery"`,
		},
		{
			name:     "which environment probe",
			cmd:      `D=/Users/dql/.cache/cobo-shots; which rsvg-convert inkscape magick convert python3 2>&1; echo "--- qlmanage ---"`,
			wantKind: ShellRecon,
			wantVerb: "recon",
			coreSub:  "which rsvg-convert",
		},
		{
			name:     "go build verify strips cd, echo banner, tail pipe",
			cmd:      `cd /Users/dql/cobo && echo "== build =="; go build -buildvcs=false ./... 2>&1 | head -20; echo "exit: $?"`,
			wantKind: ShellVerify,
			wantVerb: "build",
			coreSub:  "go build -buildvcs=false ./...",
		},
		{
			name:     "go test verify strips cd and tail",
			cmd:      `cd /Users/dql/cobo && go test ./... 2>&1 | tail -40`,
			wantKind: ShellVerify,
			wantVerb: "test",
			coreSub:  "go test ./...",
		},
		{
			name:     "mkdir mutates filesystem",
			cmd:      `cd cobo && mkdir -p /tmp/cobo-shots`,
			wantKind: ShellMutate,
			wantVerb: "run",
			coreSub:  "mkdir -p /tmp/cobo-shots",
		},
		{
			name:     "output redirection is mutation even on echo",
			cmd:      `echo "secret" > /tmp/out.txt`,
			wantKind: ShellMutate,
			wantVerb: "run",
		},
		{
			name:     "sed in-place edit is mutation",
			cmd:      `sed -i '' 's/a/b/' main.go`,
			wantKind: ShellMutate,
			wantVerb: "run",
		},
		{
			name:     "git commit is mutation",
			cmd:      `git commit -m "fix"`,
			wantKind: ShellMutate,
			wantVerb: "run",
		},
		{
			name:     "find with -delete is mutation",
			cmd:      `find /tmp/x -name "*.tmp" -delete`,
			wantKind: ShellMutate,
			wantVerb: "run",
		},
		{
			name:     "awk and xargs wc pipeline is recon",
			cmd:      `find pkg/tui -name '*.go' | xargs wc -l | sort -rn | awk '{print $1, $2}' | head -20`,
			wantKind: ShellRecon,
			wantVerb: "recon",
		},
		{
			name:     "xargs rm is mutation",
			cmd:      `find /tmp/x -name '*.tmp' | xargs rm -f`,
			wantKind: ShellMutate,
			wantVerb: "run",
		},
		{
			name:     "for loop reading files is recon",
			cmd:      `for f in go.mod go.work; do head -5 "$f"; done`,
			wantKind: ShellRecon,
			wantVerb: "recon",
		},
		{
			name:     "for loop removing files is mutation",
			cmd:      `for f in a b; do rm -f "$f"; done`,
			wantKind: ShellMutate,
			wantVerb: "run",
		},
		{
			name:     "if conditional inspecting file is recon",
			cmd:      `if [ -f go.mod ]; then cat go.mod; fi`,
			wantKind: ShellRecon,
			wantVerb: "recon",
		},
		{
			name:     "gh brew docker kubectl read-only commands are recon",
			cmd:      `gh pr list && brew list && docker ps && kubectl get pods`,
			wantKind: ShellRecon,
			wantVerb: "recon",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyShell(tc.cmd)
			if got.Kind != tc.wantKind || got.Verb != tc.wantVerb {
				t.Fatalf("ClassifyShell(%q) = %+v, want kind=%v verb=%q", tc.cmd, got, tc.wantKind, tc.wantVerb)
			}
			if tc.coreSub != "" && !strings.Contains(got.CoreCmd, tc.coreSub) {
				t.Fatalf("CoreCmd = %q, want substring %q", got.CoreCmd, tc.coreSub)
			}
		})
	}
}

func TestOutcomeEchoVerifyAndFailure(t *testing.T) {
	reg := NewLocalizedRegistry(i18n.ZhCN)

	testCall := CallInfo{
		Name:   "shell",
		Args:   map[string]any{"command": "cd /Users/dql/cobo && go test ./pkg/tui/..."},
		Result: "ok  \tgithub.com/xcfyl/cobo/pkg/tui/render\t0.14s\nok  \tgithub.com/xcfyl/cobo/pkg/tui/scene\t0.21s\n",
	}
	if echo := reg.OutcomeEcho(testCall); !strings.Contains(echo, "2 个包通过") {
		t.Fatalf("expected 2 packages passed echo, got %q", echo)
	}

	buildCall := CallInfo{
		Name:   "shell",
		Args:   map[string]any{"command": "go build ./..."},
		Result: "",
	}
	if echo := reg.OutcomeEcho(buildCall); echo != "构建通过" {
		t.Fatalf("expected build passed echo, got %q", echo)
	}

	failCall := CallInfo{
		Name:   "shell",
		Args:   map[string]any{"command": "ls /Users/dql"},
		Result: "ls: /Users/dql: Operation not permitted\n",
		Failed: true,
	}
	if echo := reg.OutcomeEcho(failCall); !strings.Contains(echo, "Operation not permitted") {
		t.Fatalf("expected failure error echo, got %q", echo)
	}
}
