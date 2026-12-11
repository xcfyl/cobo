//go:build !darwin && !linux

package workspace

import (
	"fmt"
	"runtime"
)

func SandboxAvailable() bool { return false }

func darwinDeveloperDirs() []string                  { return nil }
func darwinUserTempDir() string                      { return "" }
func configureDarwinDeveloperToolchain(*toolCommand) {}

func prepareSandbox(_ *toolCommand, _, _ string, _ CommandOptions, _ bool) error {
	return fmt.Errorf("%w on %s", errSandboxUnavailable, runtime.GOOS)
}
