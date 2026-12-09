package workspace

import (
	"fmt"
	"os"
)

const seatbeltExecutable = "/usr/bin/sandbox-exec"

func SandboxAvailable() bool {
	info, err := os.Stat(seatbeltExecutable)
	return err == nil && !info.IsDir()
}

func prepareSandbox(c *toolCommand, root, _ string, opts CommandOptions, _ bool) error {
	if !SandboxAvailable() {
		return fmt.Errorf("%w: macOS Seatbelt sandbox-exec is unavailable", errSandboxUnavailable)
	}
	if opts.Sandbox == ModeWorkspaceWrite {
		c.tmpDir, _ = os.MkdirTemp("/private/tmp", "cobo-cmd-*")
		if c.tmpDir != "" {
			c.env = withEnvOverride(c.env, "TMPDIR", c.tmpDir)
		}
	}
	policy, err := SeatbeltPolicyWithOptions(root, c.tmpDir, opts)
	if err != nil {
		return err
	}
	c.args = append([]string{"-p", policy, "--", c.program}, c.args...)
	c.program = seatbeltExecutable
	return nil
}
