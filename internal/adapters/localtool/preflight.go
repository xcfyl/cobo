package localtool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/app"
)

type limitedWriter struct {
	buf bytes.Buffer
	max int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if remaining := w.max - w.buf.Len(); remaining > 0 {
		w.buf.Write(p[:min(len(p), remaining)])
	}
	return len(p), nil
}

// RunPreflight fires on successful, non-empty stdout and treats exit 1 with
// empty stderr as a normal no-match result.
func (f Factory) RunPreflight(ctx context.Context, dir, script string, opts app.TriggerPreflightOptions) (string, bool, error) {
	const timeout = 30 * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, cleanup, err := workspace.NewCommandWithOptions(ctx, dir, dir, "/bin/sh", []string{"-c", script}, workspace.CommandOptions{
		Sandbox:       opts.Mode,
		HomeDir:       f.HomeDir,
		AllowNetwork:  opts.AllowNetwork,
		WritablePaths: opts.WritablePaths,
		ExtraReadDirs: opts.ExtraReadDirs,
	})
	if err != nil {
		return "", false, err
	}
	defer cleanup()
	stdout, stderr := &limitedWriter{max: 32 << 10}, &limitedWriter{max: 4096}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	if err == nil {
		out := strings.TrimSpace(stdout.buf.String())
		return out, out != "", nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", false, fmt.Errorf("preflight command timed out after %s", timeout)
	}
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	if detail := strings.TrimSpace(stderr.buf.String()); detail != "" {
		return "", false, errors.New(detail)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return "", false, nil
	}
	return "", false, err
}
