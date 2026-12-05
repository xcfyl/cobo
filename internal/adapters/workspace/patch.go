package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"cobo.local/agent/internal/agent"
)

type PatchHunk struct {
	Old string `json:"old"`
	New string `json:"new"`
}

type FilePatch struct {
	Path    string      `json:"path"`
	Create  bool        `json:"create,omitempty"`
	Delete  bool        `json:"delete,omitempty"`
	Content string      `json:"content,omitempty"`
	Hunks   []PatchHunk `json:"hunks,omitempty"`
}

// ApplyPatch validates and applies a multi-file, multi-hunk patch atomically
// per file after all targets pass path, stale-read, and unique-match checks.
func (w *Workspace) ApplyPatch(ctx context.Context, files []FilePatch) (string, error) {
	if len(files) == 0 {
		return "", errors.New("provide at least one file operation")
	}
	if len(files) > 32 {
		return "", errors.New("patch exceeds maximum of 32 files")
	}

	type prepared struct {
		path    string
		create  bool
		del     bool
		perm    fs.FileMode
		before  []byte
		after   string
		hunks   int
	}

	plans := make([]prepared, 0, len(files))
	seen := make(map[string]bool, len(files))

	for _, fp := range files {
		clean, err := CleanPath(fp.Path)
		if err != nil {
			return "", fmt.Errorf("%s: %w", fp.Path, err)
		}
		if seen[clean] {
			return "", fmt.Errorf("duplicate target %s in patch", clean)
		}
		seen[clean] = true
		if fp.Create && fp.Delete {
			return "", fmt.Errorf("%s: create and delete cannot both be set", clean)
		}

		info, statErr := w.root.Lstat(clean)
		switch {
		case fp.Create:
			if !errors.Is(statErr, fs.ErrNotExist) {
				return "", fmt.Errorf("%s: create requires a missing file", clean)
			}
			if len(fp.Hunks) > 0 {
				return "", fmt.Errorf("%s: create uses content rather than hunks", clean)
			}
			if len(fp.Content) > 1<<20 {
				return "", fmt.Errorf("%s: content exceeds file size limit", clean)
			}
			plans = append(plans, prepared{path: clean, create: true, perm: 0644, after: fp.Content})

		case fp.Delete:
			if statErr != nil {
				return "", fmt.Errorf("%s: %w", clean, statErr)
			}
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("%s: delete requires a regular file", clean)
			}
			if len(fp.Hunks) > 0 || fp.Content != "" {
				return "", fmt.Errorf("%s: delete does not accept content or hunks", clean)
			}
			before, err := w.Read(clean, 1<<20)
			if err != nil {
				return "", fmt.Errorf("%s: %w", clean, err)
			}
			if err := w.checkStale(clean, before); err != nil {
				return "", err
			}
			plans = append(plans, prepared{path: clean, del: true, before: before})

		default:
			if statErr != nil {
				return "", fmt.Errorf("%s: %w", clean, statErr)
			}
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("%s: edit requires a regular file", clean)
			}
			if len(fp.Hunks) == 0 || fp.Content != "" {
				return "", fmt.Errorf("%s: supply one or more hunks to edit an existing file", clean)
			}
			before, err := w.Read(clean, 1<<20)
			if err != nil {
				return "", fmt.Errorf("%s: %w", clean, err)
			}
			if err := w.checkStale(clean, before); err != nil {
				return "", err
			}
			updated := string(before)
			for idx, h := range fp.Hunks {
				if h.Old == "" {
					return "", fmt.Errorf("%s: hunk %d requires non-empty old text", clean, idx+1)
				}
				matches := strings.Count(updated, h.Old)
				if matches != 1 {
					return "", fmt.Errorf("%s: hunk %d old text matched %d times (must match exactly once)", clean, idx+1, matches)
				}
				updated = strings.Replace(updated, h.Old, h.New, 1)
				if len(updated) > 1<<20 {
					return "", fmt.Errorf("%s: edited file exceeds size limit", clean)
				}
			}
			plans = append(plans, prepared{
				path:   clean,
				perm:   info.Mode().Perm(),
				before: before,
				after:  updated,
				hunks:  len(fp.Hunks),
			})
		}
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}

	var summary strings.Builder
	fmt.Fprintf(&summary, "Applied patch to %d file(s):\n", len(plans))
	for _, plan := range plans {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		switch {
		case plan.del:
			current, err := w.Read(plan.path, 1<<20)
			if err != nil {
				return "", fmt.Errorf("%s: %w", plan.path, err)
			}
			if !bytes.Equal(current, plan.before) {
				return "", fmt.Errorf("%s: file changed while preparing patch; reread it", plan.path)
			}
			if err := w.root.Remove(plan.path); err != nil {
				return "", fmt.Errorf("%s: %w", plan.path, err)
			}
			w.clearStamp(plan.path)
			fmt.Fprintf(&summary, "- deleted %s\n", plan.path)

		case plan.create:
			if dir := filepath.Dir(plan.path); dir != "." {
				if err := w.root.MkdirAll(dir, 0755); err != nil {
					return "", fmt.Errorf("%s: %w", plan.path, err)
				}
			}
			if err := w.writeAtomic(plan.path, plan.after, plan.perm, true, nil); err != nil {
				return "", fmt.Errorf("%s: %w", plan.path, err)
			}
			w.recordStamp(plan.path, []byte(plan.after))
			fmt.Fprintf(&summary, "- created %s\n", plan.path)

		default:
			if err := w.writeAtomic(plan.path, plan.after, plan.perm, false, plan.before); err != nil {
				return "", fmt.Errorf("%s: %w", plan.path, err)
			}
			w.recordStamp(plan.path, []byte(plan.after))
			fmt.Fprintf(&summary, "- updated %s (%d hunk(s))\n", plan.path, plan.hunks)
		}
	}
	return summary.String(), nil
}

func (w *Workspace) writeAtomic(clean, content string, perm fs.FileMode, create bool, expectedBefore []byte) error {
	if perm == 0 {
		perm = 0644
	}
	tmp := filepath.Join(filepath.Dir(clean), ".cobo-"+agent.ID())
	f, err := w.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer w.root.Remove(tmp)
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if create {
		return w.root.Link(tmp, clean)
	}
	current, err := w.Read(clean, 1<<20)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, expectedBefore) {
		return errors.New("file changed while preparing edit; reread it")
	}
	return w.root.Rename(tmp, clean)
}
