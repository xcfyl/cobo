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
	Path      string      `json:"path"`
	Create    bool        `json:"create,omitempty"`
	Delete    bool        `json:"delete,omitempty"`
	Overwrite bool        `json:"overwrite,omitempty"`
	RenameTo  string      `json:"renameTo,omitempty"`
	Content   string      `json:"content,omitempty"`
	Hunks     []PatchHunk `json:"hunks,omitempty"`
}

// ApplyPatch validates and applies a multi-file, multi-hunk patch atomically
// per file without enforcing prior read_file stamps.
func (w *Workspace) ApplyPatch(ctx context.Context, files []FilePatch) (string, error) {
	return w.ApplyPatchWithOptions(ctx, files, false)
}

// ApplyPatchWithOptions validates and applies a multi-file, multi-hunk patch
// atomically per file after all targets pass path, optional read-before-edit,
// stale-read, destination collision, and 3-tier unique-match checks.
func (w *Workspace) ApplyPatchWithOptions(ctx context.Context, files []FilePatch, requireRead bool) (string, error) {
	if len(files) == 0 {
		return "", errors.New("provide at least one file operation")
	}
	if len(files) > 32 {
		return "", errors.New("patch exceeds maximum of 32 files")
	}

	type prepared struct {
		path      string
		renameTo  string
		create    bool
		overwrite bool
		existed   bool
		del       bool
		perm      fs.FileMode
		before    []byte
		after     string
		hunks     int
	}

	plans := make([]prepared, 0, len(files))
	seenSrc := make(map[string]bool, len(files))
	seenDest := make(map[string]bool, len(files))

	for _, fp := range files {
		clean, err := CleanPath(fp.Path)
		if err != nil {
			return "", fmt.Errorf("%s: %w", fp.Path, err)
		}
		if seenSrc[clean] {
			return "", fmt.Errorf("duplicate target %s in patch", clean)
		}
		seenSrc[clean] = true

		modeCount := 0
		if fp.Create {
			modeCount++
		}
		if fp.Delete {
			modeCount++
		}
		if fp.Overwrite {
			modeCount++
		}
		if modeCount > 1 {
			return "", fmt.Errorf("%s: create, delete, and overwrite are mutually exclusive", clean)
		}

		var renameTo string
		if strings.TrimSpace(fp.RenameTo) != "" {
			if fp.Create || fp.Delete {
				return "", fmt.Errorf("%s: renameTo cannot be combined with create or delete", clean)
			}
			rt, err := CleanPath(fp.RenameTo)
			if err != nil {
				return "", fmt.Errorf("%s: renameTo %s: %w", clean, fp.RenameTo, err)
			}
			renameTo = rt
			if renameTo != clean {
				if _, err := w.root.Lstat(renameTo); !errors.Is(err, fs.ErrNotExist) {
					if err == nil {
						return "", fmt.Errorf("%s: rename destination %s already exists", clean, renameTo)
					}
					return "", fmt.Errorf("%s: rename destination %s: %w", clean, renameTo, err)
				}
			}
		}

		dest := clean
		if renameTo != "" {
			dest = renameTo
		}
		if !fp.Delete {
			if seenDest[dest] {
				return "", fmt.Errorf("duplicate destination %s in patch", dest)
			}
			seenDest[dest] = true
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

		case fp.Overwrite:
			if len(fp.Hunks) > 0 {
				return "", fmt.Errorf("%s: overwrite uses content rather than hunks", clean)
			}
			if len(fp.Content) > 1<<20 {
				return "", fmt.Errorf("%s: content exceeds file size limit", clean)
			}
			if renameTo != "" && renameTo != clean {
				if statErr != nil {
					return "", fmt.Errorf("%s: %w", clean, statErr)
				}
				if !info.Mode().IsRegular() {
					return "", fmt.Errorf("%s: overwrite requires a regular file", clean)
				}
				var before []byte
				if raw, rerr := w.Read(clean, 1<<20); rerr == nil {
					before = raw
				}
				plans = append(plans, prepared{
					path:      clean,
					renameTo:  renameTo,
					overwrite: true,
					existed:   true,
					perm:      info.Mode().Perm(),
					before:    before,
					after:     fp.Content,
				})
				continue
			}
			if errors.Is(statErr, fs.ErrNotExist) {
				plans = append(plans, prepared{
					path:      clean,
					overwrite: true,
					existed:   false,
					perm:      0644,
					after:     fp.Content,
				})
			} else if statErr != nil {
				return "", fmt.Errorf("%s: %w", clean, statErr)
			} else if !info.Mode().IsRegular() {
				return "", fmt.Errorf("%s: overwrite requires a regular file", clean)
			} else {
				var before []byte
				if raw, rerr := w.Read(clean, 1<<20); rerr == nil {
					before = raw
				}
				plans = append(plans, prepared{
					path:      clean,
					overwrite: true,
					existed:   true,
					perm:      info.Mode().Perm(),
					before:    before,
					after:     fp.Content,
				})
			}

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
			plans = append(plans, prepared{path: clean, del: true, existed: true, before: before})

		default:
			if statErr != nil {
				return "", fmt.Errorf("%s: %w", clean, statErr)
			}
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("%s: edit requires a regular file", clean)
			}
			if fp.Content != "" {
				return "", fmt.Errorf("%s: supply hunks (or set overwrite) to edit an existing file", clean)
			}
			isMove := renameTo != "" && renameTo != clean
			if len(fp.Hunks) == 0 && !isMove {
				return "", fmt.Errorf("%s: supply one or more hunks to edit an existing file", clean)
			}
			if requireRead && len(fp.Hunks) > 0 && !w.hasStamp(clean) {
				return "", fmt.Errorf("read before edit: call read_file on %s before editing it", clean)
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
				next, _, matches := applyUniqueMatch(updated, h.Old, h.New)
				if matches != 1 {
					return "", fmt.Errorf("%s: hunk %d old text matched %d times (must match exactly once)", clean, idx+1, matches)
				}
				updated = next
				if len(updated) > 1<<20 {
					return "", fmt.Errorf("%s: edited file exceeds size limit", clean)
				}
			}
			plans = append(plans, prepared{
				path:     clean,
				renameTo: renameTo,
				existed:  true,
				perm:     info.Mode().Perm(),
				before:   before,
				after:    updated,
				hunks:    len(fp.Hunks),
			})
		}
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}

	var summary strings.Builder
	var diffs strings.Builder
	diffBudget := 60
	appendDiff := func(label, before, after string) {
		if diffBudget <= 0 || before == after {
			return
		}
		perFile := min(24, diffBudget)
		d := compactUnifiedDiff(label, before, after, perFile)
		if d == "" {
			return
		}
		diffs.WriteString(d)
		diffBudget -= strings.Count(d, "\n")
	}

	fmt.Fprintf(&summary, "Applied patch to %d file(s):\n", len(plans))
	for _, plan := range plans {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		isMove := plan.renameTo != "" && plan.renameTo != plan.path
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
			appendDiff(plan.path, string(plan.before), "")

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
			appendDiff(plan.path, "", plan.after)

		case isMove:
			if !plan.overwrite {
				current, err := w.Read(plan.path, 1<<20)
				if err != nil {
					return "", fmt.Errorf("%s: %w", plan.path, err)
				}
				if !bytes.Equal(current, plan.before) {
					return "", fmt.Errorf("%s: file changed while preparing patch; reread it", plan.path)
				}
			}
			if dir := filepath.Dir(plan.renameTo); dir != "." {
				if err := w.root.MkdirAll(dir, 0755); err != nil {
					return "", fmt.Errorf("%s: %w", plan.renameTo, err)
				}
			}
			if err := w.writeAtomic(plan.renameTo, plan.after, plan.perm, true, nil); err != nil {
				return "", fmt.Errorf("%s: %w", plan.renameTo, err)
			}
			if err := w.root.Remove(plan.path); err != nil {
				_ = w.root.Remove(plan.renameTo)
				return "", fmt.Errorf("%s: %w", plan.path, err)
			}
			w.clearStamp(plan.path)
			w.recordStamp(plan.renameTo, []byte(plan.after))
			switch {
			case plan.overwrite:
				fmt.Fprintf(&summary, "- renamed %s -> %s (overwritten)\n", plan.path, plan.renameTo)
			case plan.hunks > 0:
				fmt.Fprintf(&summary, "- renamed %s -> %s (%d hunk(s))\n", plan.path, plan.renameTo, plan.hunks)
			default:
				fmt.Fprintf(&summary, "- renamed %s -> %s\n", plan.path, plan.renameTo)
			}
			appendDiff(plan.renameTo, string(plan.before), plan.after)

		case plan.overwrite:
			if !plan.existed {
				if dir := filepath.Dir(plan.path); dir != "." {
					if err := w.root.MkdirAll(dir, 0755); err != nil {
						return "", fmt.Errorf("%s: %w", plan.path, err)
					}
				}
				if err := w.writeAtomic(plan.path, plan.after, plan.perm, true, nil); err != nil {
					return "", fmt.Errorf("%s: %w", plan.path, err)
				}
			} else {
				if err := w.writeAtomicReplace(plan.path, plan.after, plan.perm); err != nil {
					return "", fmt.Errorf("%s: %w", plan.path, err)
				}
			}
			w.recordStamp(plan.path, []byte(plan.after))
			fmt.Fprintf(&summary, "- overwritten %s\n", plan.path)
			appendDiff(plan.path, string(plan.before), plan.after)

		default:
			if err := w.writeAtomic(plan.path, plan.after, plan.perm, false, plan.before); err != nil {
				return "", fmt.Errorf("%s: %w", plan.path, err)
			}
			w.recordStamp(plan.path, []byte(plan.after))
			fmt.Fprintf(&summary, "- updated %s (%d hunk(s))\n", plan.path, plan.hunks)
			appendDiff(plan.path, string(plan.before), plan.after)
		}
	}
	if diffs.Len() > 0 {
		summary.WriteString(diffs.String())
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

func (w *Workspace) writeAtomicReplace(clean, content string, perm fs.FileMode) error {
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
	return w.root.Rename(tmp, clean)
}

const (
	patchBeginMarker  = "*** Begin Patch"
	patchEndMarker    = "*** End Patch"
	patchAddPrefix    = "*** Add File: "
	patchUpdatePrefix = "*** Update File: "
	patchDeletePrefix = "*** Delete File: "
	patchMovePrefix   = "*** Move to: "
	patchEOFMarker    = "*** End of File"
)

func isPatchSectionHeader(line string) bool {
	return line == patchEndMarker ||
		strings.HasPrefix(line, patchAddPrefix) ||
		strings.HasPrefix(line, patchUpdatePrefix) ||
		strings.HasPrefix(line, patchDeletePrefix)
}

func isNextNonEmptyHunkBody(lines []string, idx int) bool {
	for j := idx + 1; j < len(lines); j++ {
		l := lines[j]
		if l == "" {
			continue
		}
		if isPatchSectionHeader(l) || strings.HasPrefix(l, "@@") || l == patchEOFMarker {
			return false
		}
		return l[0] == ' ' || l[0] == '-' || l[0] == '+'
	}
	return false
}

// ParseUnifiedPatch parses a Codex-style patch envelope (*** Begin Patch ...
// *** End Patch) into equivalent []FilePatch operations.
func ParseUnifiedPatch(raw string) ([]FilePatch, error) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i >= len(lines) || strings.TrimSpace(lines[i]) != patchBeginMarker {
		return nil, errors.New("patch must start with *** Begin Patch")
	}
	i++

	var files []FilePatch
	foundEnd := false

	for i < len(lines) {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			i++
			continue
		}
		if strings.TrimSpace(line) == patchEndMarker {
			foundEnd = true
			i++
			break
		}

		switch {
		case strings.HasPrefix(line, patchAddPrefix):
			path := strings.TrimSpace(strings.TrimPrefix(line, patchAddPrefix))
			if path == "" {
				return nil, fmt.Errorf("line %d: *** Add File requires a path", i+1)
			}
			i++
			var added []string
			noTrailingNL := false
			for i < len(lines) {
				cur := lines[i]
				if isPatchSectionHeader(strings.TrimSpace(cur)) {
					break
				}
				if strings.TrimSpace(cur) == patchEOFMarker || cur == `\ No newline at end of file` {
					noTrailingNL = true
					i++
					continue
				}
				if cur == "" {
					if isNextNonEmptyAddLine(lines, i) {
						return nil, fmt.Errorf("line %d: add file line must start with '+'", i+1)
					}
					i++
					continue
				}
				if cur[0] != '+' {
					return nil, fmt.Errorf("line %d: add file line must start with '+': %q", i+1, cur)
				}
				added = append(added, cur[1:])
				i++
			}
			content := ""
			if len(added) > 0 {
				content = strings.Join(added, "\n")
				if !noTrailingNL {
					content += "\n"
				}
			}
			files = append(files, FilePatch{Path: path, Create: true, Content: content})

		case strings.HasPrefix(line, patchDeletePrefix):
			path := strings.TrimSpace(strings.TrimPrefix(line, patchDeletePrefix))
			if path == "" {
				return nil, fmt.Errorf("line %d: *** Delete File requires a path", i+1)
			}
			i++
			for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
				i++
			}
			if i < len(lines) && !isPatchSectionHeader(strings.TrimSpace(lines[i])) {
				return nil, fmt.Errorf("line %d: unexpected line in *** Delete File section: %q", i+1, lines[i])
			}
			files = append(files, FilePatch{Path: path, Delete: true})

		case strings.HasPrefix(line, patchUpdatePrefix):
			path := strings.TrimSpace(strings.TrimPrefix(line, patchUpdatePrefix))
			if path == "" {
				return nil, fmt.Errorf("line %d: *** Update File requires a path", i+1)
			}
			i++
			fp := FilePatch{Path: path}
			if i < len(lines) && strings.HasPrefix(lines[i], patchMovePrefix) {
				dest := strings.TrimSpace(strings.TrimPrefix(lines[i], patchMovePrefix))
				if dest == "" {
					return nil, fmt.Errorf("line %d: *** Move to requires a destination path", i+1)
				}
				fp.RenameTo = dest
				i++
			}

			var oldLines, newLines []string
			inHunk := false
			sawBody := false
			eofHunk := false
			flushHunk := func(atLine int) error {
				if !sawBody {
					return nil
				}
				if len(oldLines) == 0 {
					return fmt.Errorf("line %d: update hunk for %s requires at least one context or removed line", atLine, path)
				}
				oldText := strings.Join(oldLines, "\n")
				newText := strings.Join(newLines, "\n")
				if len(newLines) == 0 && !eofHunk {
					oldText += "\n"
				}
				fp.Hunks = append(fp.Hunks, PatchHunk{Old: oldText, New: newText})
				oldLines = nil
				newLines = nil
				sawBody = false
				eofHunk = false
				return nil
			}

			for i < len(lines) {
				cur := lines[i]
				trimmed := strings.TrimSpace(cur)
				if isPatchSectionHeader(trimmed) {
					break
				}
				if strings.HasPrefix(cur, patchMovePrefix) {
					return nil, fmt.Errorf("line %d: *** Move to must immediately follow *** Update File", i+1)
				}
				if cur == "@@" || strings.HasPrefix(cur, "@@ ") || strings.HasPrefix(cur, "@@\t") {
					if err := flushHunk(i + 1); err != nil {
						return nil, err
					}
					inHunk = true
					i++
					continue
				}
				if trimmed == patchEOFMarker {
					eofHunk = true
					if err := flushHunk(i + 1); err != nil {
						return nil, err
					}
					inHunk = false
					i++
					continue
				}
				if cur == `\ No newline at end of file` {
					eofHunk = true
					i++
					continue
				}
				if cur == "" {
					if inHunk && isNextNonEmptyHunkBody(lines, i) {
						oldLines = append(oldLines, "")
						newLines = append(newLines, "")
						sawBody = true
					}
					i++
					continue
				}
				switch cur[0] {
				case ' ':
					inHunk = true
					sawBody = true
					oldLines = append(oldLines, cur[1:])
					newLines = append(newLines, cur[1:])
				case '-':
					inHunk = true
					sawBody = true
					oldLines = append(oldLines, cur[1:])
				case '+':
					inHunk = true
					sawBody = true
					newLines = append(newLines, cur[1:])
				default:
					return nil, fmt.Errorf("line %d: unexpected line in update patch for %s: %q", i+1, path, cur)
				}
				i++
			}
			if err := flushHunk(i); err != nil {
				return nil, err
			}
			if len(fp.Hunks) == 0 && fp.RenameTo == "" {
				return nil, fmt.Errorf("update section for %s has no hunks or rename target", path)
			}
			files = append(files, fp)

		default:
			return nil, fmt.Errorf("line %d: unrecognized patch directive %q", i+1, line)
		}
	}

	if !foundEnd {
		return nil, errors.New("patch is missing *** End Patch marker")
	}
	for i < len(lines) {
		if strings.TrimSpace(lines[i]) != "" {
			return nil, fmt.Errorf("line %d: unexpected trailing content after *** End Patch: %q", i+1, lines[i])
		}
		i++
	}
	if len(files) == 0 {
		return nil, errors.New("patch contains no file operations")
	}
	return files, nil
}

func isNextNonEmptyAddLine(lines []string, idx int) bool {
	for j := idx + 1; j < len(lines); j++ {
		l := lines[j]
		if l == "" {
			continue
		}
		if isPatchSectionHeader(strings.TrimSpace(l)) || strings.TrimSpace(l) == patchEOFMarker {
			return false
		}
		return true
	}
	return false
}
