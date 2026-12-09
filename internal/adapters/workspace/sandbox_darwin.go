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
	var err error
	c.tmpDir, err = os.MkdirTemp("/private/tmp", "cobo-cmd-*")
	if err != nil {
		return err
	}
	if opts.Sandbox == ModeWorkspaceWrite {
		workspaceWriteEnvironment(c, c.tmpDir)
	} else {
		c.env = withEnvOverride(c.env, "TMPDIR", c.tmpDir)
	}
	policy, err := SeatbeltPolicyWithOptions(root, c.tmpDir, opts)
	if err != nil {
		return err
	}
	c.args = append([]string{"-p", policy, "--", c.program}, c.args...)
	c.program = seatbeltExecutable
	return nil
}
