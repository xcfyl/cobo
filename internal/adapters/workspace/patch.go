package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
)

type PatchHunk struct {
	Old       string   `json:"old"`
	New       string   `json:"new"`
	Context   []string `json:"-"` // optional stacked @@ anchor headers from unified patch text
	StartLine int      `json:"-"` // optional 1-based source line from @@ -L,N +L,N @@
	EOF       bool     `json:"-"` // hunk terminated by *** End of File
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
	plans, err := w.preparePatch(files, requireRead)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return w.applyPreparedPatch(ctx, plans)
}

type preparedPatch struct {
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

// ValidateFilePatches checks the pure structural invariants of a patch batch
// without performing any filesystem I/O, so callers can reject malformed patch
// arguments before prompting for approval.
func ValidateFilePatches(files []FilePatch) error {
	return ValidateFilePatchesWithOptions(files, "", "", false)
}

// ValidateFilePatchesWithOptions checks the pure structural invariants of a
// patch batch without performing filesystem writes. When allowExternal is true
// (full-access mode), explicit external host paths are permitted subject to
// .git and Cobo data directory guardrails.
func ValidateFilePatchesWithOptions(files []FilePatch, workspaceDir, coboHome string, allowExternal bool) error {
	if len(files) == 0 {
		return errors.New("provide at least one file operation")
	}
	if len(files) > 32 {
		return errors.New("patch exceeds maximum of 32 files")
	}
	cleanPatchPath := func(raw string) (string, error) {
		if raw != "" && filepath.IsLocal(raw) {
			return CleanPath(raw)
		}
		if allowExternal {
			return validateExternalFilePath(workspaceDir, coboHome, raw)
		}
		return CleanPath(raw)
	}
	seenSrc := make(map[string]bool, len(files))
	seenDest := make(map[string]bool, len(files))
	for _, fp := range files {
		clean, err := cleanPatchPath(fp.Path)
		if err != nil {
			return fmt.Errorf("%s: %w", fp.Path, err)
		}
		if seenSrc[clean] {
			return fmt.Errorf("duplicate target %s in patch", clean)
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
			return fmt.Errorf("%s: create, delete, and overwrite are mutually exclusive", clean)
		}

		var renameTo string
		if strings.TrimSpace(fp.RenameTo) != "" {
			if fp.Create || fp.Delete {
				return fmt.Errorf("%s: renameTo cannot be combined with create or delete", clean)
			}
			rt, err := cleanPatchPath(fp.RenameTo)
			if err != nil {
				return fmt.Errorf("%s: renameTo %s: %w", clean, fp.RenameTo, err)
			}
			renameTo = rt
		}
		dest := clean
		if renameTo != "" {
			dest = renameTo
		}
		if !fp.Delete {
			if seenDest[dest] {
				return fmt.Errorf("duplicate destination %s in patch", dest)
			}
			seenDest[dest] = true
		}

		switch {
		case fp.Create:
			if len(fp.Hunks) > 0 {
				return fmt.Errorf("%s: create uses content rather than hunks", clean)
			}
			if len(fp.Content) > 1<<20 {
				return fmt.Errorf("%s: content exceeds file size limit", clean)
			}
		case fp.Overwrite:
			if len(fp.Hunks) > 0 {
				return fmt.Errorf("%s: overwrite uses content rather than hunks", clean)
			}
			if len(fp.Content) > 1<<20 {
				return fmt.Errorf("%s: content exceeds file size limit", clean)
			}
		case fp.Delete:
			if len(fp.Hunks) > 0 || fp.Content != "" {
				return fmt.Errorf("%s: delete does not accept content or hunks", clean)
			}
		default:
			if fp.Content != "" {
				return fmt.Errorf("%s: supply hunks (or set overwrite) to edit an existing file", clean)
			}
			isMove := renameTo != "" && renameTo != clean
			if len(fp.Hunks) == 0 && !isMove {
				return fmt.Errorf("%s: supply one or more hunks to edit an existing file", clean)
			}
			for idx, h := range fp.Hunks {
				if h.Old == "" {
					return fmt.Errorf("%s: hunk %d requires non-empty old text", clean, idx+1)
				}
			}
		}
	}
	return nil
}

func (w *Workspace) preparePatch(files []FilePatch, requireRead bool) ([]preparedPatch, error) {
	allowExternal, home := w.isFullAccess()
	if err := ValidateFilePatchesWithOptions(files, w.dir, home, allowExternal); err != nil {
		return nil, err
	}

	plans := make([]preparedPatch, 0, len(files))

	for _, fp := range files {
		clean, _, err := w.resolveTargetPath(fp.Path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", fp.Path, err)
		}
		var renameTo string
		if strings.TrimSpace(fp.RenameTo) != "" {
			rt, _, err := w.resolveTargetPath(fp.RenameTo)
			if err != nil {
				return nil, fmt.Errorf("%s: renameTo %s: %w", clean, fp.RenameTo, err)
			}
			renameTo = rt
			if renameTo != clean {
				if _, err := w.lstatTarget(renameTo); !errors.Is(err, fs.ErrNotExist) {
					if err == nil {
						return nil, fmt.Errorf("%s: rename destination %s already exists", clean, renameTo)
					}
					return nil, fmt.Errorf("%s: rename destination %s: %w", clean, renameTo, err)
				}
			}
		}

		info, statErr := w.lstatTarget(clean)
		switch {
		case fp.Create:
			if !errors.Is(statErr, fs.ErrNotExist) {
				if statErr == nil {
					return nil, fmt.Errorf("%s: create requires a missing file (file already exists; pass hunks to edit or set overwrite=true)", clean)
				}
				return nil, fmt.Errorf("%s: %w", clean, statErr)
			}
			plans = append(plans, preparedPatch{path: clean, create: true, perm: 0644, after: fp.Content})

		case fp.Overwrite:
			if len(fp.Hunks) > 0 {
				return nil, fmt.Errorf("%s: overwrite uses content rather than hunks", clean)
			}
			if len(fp.Content) > 1<<20 {
				return nil, fmt.Errorf("%s: content exceeds file size limit", clean)
			}
			if renameTo != "" && renameTo != clean {
				if statErr != nil {
					return nil, fmt.Errorf("%s: %w", clean, statErr)
				}
				if !info.Mode().IsRegular() {
					return nil, fmt.Errorf("%s: overwrite requires a regular file", clean)
				}
				var before []byte
				if raw, rerr := w.readTarget(clean, 1<<20); rerr == nil {
					before = raw
				}
				plans = append(plans, preparedPatch{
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
				plans = append(plans, preparedPatch{
					path:      clean,
					overwrite: true,
					existed:   false,
					perm:      0644,
					after:     fp.Content,
				})
			} else if statErr != nil {
				return nil, fmt.Errorf("%s: %w", clean, statErr)
			} else if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s: overwrite requires a regular file", clean)
			} else {
				var before []byte
				if raw, rerr := w.readTarget(clean, 1<<20); rerr == nil {
					before = raw
				}
				plans = append(plans, preparedPatch{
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
				return nil, fmt.Errorf("%s: %w", clean, statErr)
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s: delete requires a regular file", clean)
			}
			if len(fp.Hunks) > 0 || fp.Content != "" {
				return nil, fmt.Errorf("%s: delete does not accept content or hunks", clean)
			}
			before, err := w.readTarget(clean, 1<<20)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", clean, err)
			}
			if err := w.checkStale(clean, before); err != nil {
				return nil, err
			}
			plans = append(plans, preparedPatch{path: clean, del: true, existed: true, before: before})

		default:
			if statErr != nil {
				return nil, fmt.Errorf("%s: %w", clean, statErr)
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s: edit requires a regular file", clean)
			}
			if fp.Content != "" {
				return nil, fmt.Errorf("%s: supply hunks (or set overwrite) to edit an existing file", clean)
			}
			isMove := renameTo != "" && renameTo != clean
			if len(fp.Hunks) == 0 && !isMove {
				return nil, fmt.Errorf("%s: supply one or more hunks to edit an existing file", clean)
			}
			if requireRead && len(fp.Hunks) > 0 && !w.hasStamp(clean) {
				return nil, fmt.Errorf("read before edit: call read_file on %s before editing it", clean)
			}
			before, err := w.readTarget(clean, 1<<20)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", clean, err)
			}
			if err := w.checkStale(clean, before); err != nil {
				return nil, err
			}
			updated := string(before)
			cursorLine := 0
			for idx, h := range fp.Hunks {
				if h.Old == "" {
					return nil, fmt.Errorf("%s: hunk %d requires non-empty old text", clean, idx+1)
				}
				next, nextCursor, errMsg := applyPatchHunk(updated, h, cursorLine)
				if errMsg != "" {
					return nil, fmt.Errorf("%s: hunk %d %s", clean, idx+1, errMsg)
				}
				updated = next
				cursorLine = nextCursor
				if len(updated) > 1<<20 {
					return nil, fmt.Errorf("%s: edited file exceeds size limit", clean)
				}
			}
			plans = append(plans, preparedPatch{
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

	return plans, nil
}

// PatchProgressError reports a failure during the write phase. Remaining includes
// the failing operation, whose paths should be inspected before retrying.
type PatchProgressError struct {
	Applied   []string
	Remaining []string
	Err       error
}

func (e *PatchProgressError) Error() string {
	return fmt.Sprintf("patch stopped after %d of %d operations: %v", len(e.Applied), len(e.Applied)+len(e.Remaining), e.Err)
}

func (e *PatchProgressError) Unwrap() error { return e.Err }

func (p preparedPatch) label() string {
	if p.renameTo != "" && p.renameTo != p.path {
		return p.path + " -> " + p.renameTo
	}
	return p.path
}

func (w *Workspace) applyPreparedPatch(ctx context.Context, plans []preparedPatch) (string, error) {
	var summary, diffs, synNotes strings.Builder
	diffBudget := 60
	for i, plan := range plans {
		file, description, err := "", "", ctx.Err()
		if err == nil {
			file, description, err = w.applyPatchFile(plan)
		}
		if err != nil {
			progress := &PatchProgressError{Err: err, Applied: make([]string, 0, i), Remaining: make([]string, 0, len(plans)-i)}
			for _, applied := range plans[:i] {
				progress.Applied = append(progress.Applied, applied.label())
			}
			for _, pending := range plans[i:] {
				progress.Remaining = append(progress.Remaining, pending.label())
			}
			return fmt.Sprintf("Applied patch to %d file(s) before stopping:\n%sInspect before retrying:\n- %s\n%s",
				i, summary.String(), strings.Join(progress.Remaining, "\n- "), diffs.String()), progress
		}
		fmt.Fprintf(&summary, "- %s\n", description)
		if diffBudget > 0 && string(plan.before) != plan.after {
			diff := compactUnifiedDiff(file, string(plan.before), plan.after, min(24, diffBudget))
			diffs.WriteString(diff)
			diffBudget -= strings.Count(diff, "\n")
		}
		if !plan.del {
			if syn := checkInprocSyntaxDelta(file, string(plan.before), plan.after); syn != "" {
				synNotes.WriteByte('\n')
				synNotes.WriteString(syn)
			}
		}
	}
	out := fmt.Sprintf("Applied patch to %d file(s):\n%s%s", len(plans), summary.String(), diffs.String())
	if synNotes.Len() > 0 {
		out += "\n" + synNotes.String()
	}
	return out, nil
}

func (w *Workspace) applyPatchFile(plan preparedPatch) (file, description string, err error) {
	switch {
	case plan.del:
		if err := w.verifyPatchInput(plan); err != nil {
			return "", "", err
		}
		if err := w.removeTarget(plan.path); err != nil {
			return "", "", fmt.Errorf("%s: %w", plan.path, err)
		}
		w.clearStamp(plan.path)
		return plan.path, "deleted " + plan.path, nil
	case plan.renameTo != "" && plan.renameTo != plan.path:
		return w.movePatchFile(plan)
	}

	switch {
	case plan.create || plan.overwrite && !plan.existed:
		err = w.createPatchFile(plan.path, plan)
	case plan.overwrite:
		err = w.writeAtomicReplace(plan.path, plan.after, plan.perm)
	default:
		err = w.writeAtomic(plan.path, plan.after, plan.perm, false, plan.before)
	}
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", plan.path, err)
	}
	w.recordStamp(plan.path, []byte(plan.after))
	switch {
	case plan.create:
		return plan.path, "created " + plan.path, nil
	case plan.overwrite:
		return plan.path, "overwritten " + plan.path, nil
	default:
		return plan.path, fmt.Sprintf("updated %s (%d hunk(s))", plan.path, plan.hunks), nil
	}
}

func (w *Workspace) movePatchFile(plan preparedPatch) (string, string, error) {
	if !plan.overwrite {
		if err := w.verifyPatchInput(plan); err != nil {
			return "", "", err
		}
	}
	if err := w.createPatchFile(plan.renameTo, plan); err != nil {
		return "", "", fmt.Errorf("%s: %w", plan.renameTo, err)
	}
	if err := w.removeTarget(plan.path); err != nil {
		failure := fmt.Errorf("%s: %w", plan.path, err)
		if cleanupErr := w.removeTarget(plan.renameTo); cleanupErr != nil && !errors.Is(cleanupErr, fs.ErrNotExist) {
			failure = errors.Join(failure, fmt.Errorf("could not remove rename destination %s: %w", plan.renameTo, cleanupErr))
		}
		return "", "", failure
	}
	w.clearStamp(plan.path)
	w.recordStamp(plan.renameTo, []byte(plan.after))
	description := "renamed " + plan.label()
	if plan.overwrite {
		description += " (overwritten)"
	} else if plan.hunks > 0 {
		description += fmt.Sprintf(" (%d hunk(s))", plan.hunks)
	}
	return plan.renameTo, description, nil
}

func (w *Workspace) verifyPatchInput(plan preparedPatch) error {
	current, err := w.readTarget(plan.path, 1<<20)
	if err != nil {
		return fmt.Errorf("%s: %w", plan.path, err)
	}
	if !bytes.Equal(current, plan.before) {
		return fmt.Errorf("%s: file changed while preparing patch; reread it", plan.path)
	}
	return nil
}

func (w *Workspace) createPatchFile(name string, plan preparedPatch) error {
	if err := w.mkdirAllTarget(filepath.Dir(name), 0755); err != nil {
		return err
	}
	return w.writeAtomic(name, plan.after, plan.perm, true, nil)
}

func (w *Workspace) writeAtomic(clean, content string, perm fs.FileMode, create bool, expectedBefore []byte) error {
	if perm == 0 {
		perm = 0644
	}
	tmp := filepath.Join(filepath.Dir(clean), ".cobo-"+agent.ID())
	f, err := w.openFileTarget(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer w.removeTarget(tmp)
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if create {
		return w.linkTarget(tmp, clean)
	}
	current, err := w.readTarget(clean, 1<<20)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, expectedBefore) {
		return errors.New("file changed while preparing edit; reread it")
	}
	return w.renameTarget(tmp, clean)
}

func (w *Workspace) writeAtomicReplace(clean, content string, perm fs.FileMode) error {
	if perm == 0 {
		perm = 0644
	}
	tmp := filepath.Join(filepath.Dir(clean), ".cobo-"+agent.ID())
	f, err := w.openFileTarget(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer w.removeTarget(tmp)
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return w.renameTarget(tmp, clean)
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
			var pendingCtx []string
			pendingStart := 0
			inHunk := false
			sawBody := false
			eofHunk := false
			eofMarker := false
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
				fp.Hunks = append(fp.Hunks, PatchHunk{
					Old:       oldText,
					New:       newText,
					Context:   slices.Clone(pendingCtx),
					StartLine: pendingStart,
					EOF:       eofMarker,
				})
				oldLines = nil
				newLines = nil
				pendingCtx = nil
				pendingStart = 0
				sawBody = false
				eofHunk = false
				eofMarker = false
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
					anchor, startLine := parseHunkHeader(cur)
					if anchor != "" {
						pendingCtx = append(pendingCtx, anchor)
					}
					if startLine > 0 {
						pendingStart = startLine
					}
					inHunk = true
					i++
					continue
				}
				if trimmed == patchEOFMarker {
					eofHunk = true
					eofMarker = true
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

var unifiedHunkHeaderRe = regexp.MustCompile(`^-([0-9]+)(?:,[0-9]+)?\s+\+[0-9]+(?:,[0-9]+)?\s+@@(.*)$`)

func parseHunkHeader(line string) (anchor string, startLine int) {
	rest := strings.TrimSpace(strings.TrimPrefix(line, "@@"))
	if rest == "" {
		return "", 0
	}
	if m := unifiedHunkHeaderRe.FindStringSubmatch(rest); len(m) == 3 {
		n, _ := strconv.Atoi(m[1])
		return strings.TrimSpace(m[2]), n
	}
	return rest, 0
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func hasAnchorPrefix(trimmedLine, anchor string) bool {
	if !strings.HasPrefix(trimmedLine, anchor) {
		return false
	}
	if len(trimmedLine) == len(anchor) {
		return true
	}
	if len(anchor) > 0 && isIdentByte(anchor[len(anchor)-1]) && isIdentByte(trimmedLine[len(anchor)]) {
		return false
	}
	return true
}

func findAnchorLines(content string, spans []lineSpan, anchor string, startLine, endLine int) []int {
	if startLine < 0 {
		startLine = 0
	}
	if endLine > len(spans) {
		endLine = len(spans)
	}
	var exact, prefixed []int
	for i := startLine; i < endLine; i++ {
		trimmed := strings.TrimSpace(content[spans[i].start:spans[i].textEnd])
		if trimmed == anchor {
			exact = append(exact, i)
		} else if len(exact) == 0 && hasAnchorPrefix(trimmed, anchor) {
			prefixed = append(prefixed, i)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return prefixed
}

func indentWidth(ws string) int {
	w := 0
	for i := 0; i < len(ws); i++ {
		if ws[i] == '\t' {
			w += 4
		} else {
			w++
		}
	}
	return w
}

// scopeEndLine returns the exclusive line index ending the block opened at
// anchorLine for both brace-delimited and indentation-delimited languages.
func scopeEndLine(content string, spans []lineSpan, anchorLine int) int {
	anchorRaw := content[spans[anchorLine].start:spans[anchorLine].textEnd]
	baseIndent := indentWidth(leadingWS(anchorRaw))
	for j := anchorLine + 1; j < len(spans); j++ {
		raw := content[spans[j].start:spans[j].textEnd]
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if indentWidth(leadingWS(raw)) <= baseIndent {
			if strings.HasPrefix(trimmed, "}") || strings.HasPrefix(trimmed, ")") || strings.HasPrefix(trimmed, "]") {
				if strings.HasSuffix(trimmed, "{") {
					continue
				}
				return j + 1
			}
			return j
		}
	}
	return len(spans)
}

func lineRangeBytes(content string, spans []lineSpan, startLine, endLine int) (int, int) {
	if startLine >= len(spans) || startLine >= endLine {
		return len(content), len(content)
	}
	if endLine >= len(spans) {
		return spans[startLine].start, len(content)
	}
	return spans[startLine].start, spans[endLine].start
}

type anchorMatch struct {
	lines     []int
	missing   string
	ambiguous string
}

func resolveAnchorChain(content string, spans []lineSpan, anchors []string, startLine, endLine int) anchorMatch {
	hits := findAnchorLines(content, spans, anchors[0], startLine, endLine)
	if len(hits) == 0 {
		return anchorMatch{missing: anchors[0]}
	}
	if len(anchors) == 1 {
		if len(hits) > 1 {
			return anchorMatch{lines: hits, ambiguous: anchors[0]}
		}
		return anchorMatch{lines: hits}
	}
	var resolved []int
	var lastMissing string
	for _, hit := range hits {
		childStart := hit + 1
		childEnd := scopeEndLine(content, spans, hit)
		if childEnd <= childStart {
			childEnd = endLine
		}
		sub := resolveAnchorChain(content, spans, anchors[1:], childStart, childEnd)
		if len(sub.lines) > 0 {
			resolved = append(resolved, sub.lines...)
		} else if sub.missing != "" && lastMissing == "" {
			lastMissing = sub.missing
		}
	}
	if len(resolved) == 0 {
		if lastMissing == "" {
			lastMissing = anchors[1]
		}
		return anchorMatch{missing: lastMissing}
	}
	if len(resolved) > 1 {
		return anchorMatch{lines: resolved, ambiguous: anchors[len(anchors)-1]}
	}
	return anchorMatch{lines: resolved}
}

type sliceHit struct {
	start int
	end   int
	tier  string
	count int
	base  int
}

func matchWithinAnchor(content string, spans []lineSpan, anchorLine int, old string) sliceHit {
	scopeEnd := scopeEndLine(content, spans, anchorLine)
	tryLines := func(fromLine, toLine int) sliceHit {
		bStart, bEnd := lineRangeBytes(content, spans, fromLine, toLine)
		if bStart >= bEnd {
			return sliceHit{base: bStart}
		}
		s, e, tier, count := findUniqueMatch(content[bStart:bEnd], old)
		return sliceHit{start: bStart + s, end: bStart + e, tier: tier, count: count, base: bStart}
	}
	// Prefer the hunk body strictly after the anchor line inside its enclosing block.
	if hit := tryLines(anchorLine+1, scopeEnd); hit.count > 0 {
		return hit
	}
	// Accept hunks that repeat the anchor line itself as leading context.
	if hit := tryLines(anchorLine, scopeEnd); hit.count > 0 {
		return hit
	}
	// Fall back to the tail after section comments or single-line marker anchors.
	return tryLines(anchorLine+1, len(spans))
}

func shiftedFailureHint(content string, baseOffset int, slice, old, tier string, count int) string {
	if count > 1 {
		relLines := findMatchLines(slice, old, tier, 5)
		lineBias := lineNumberAt(content, baseOffset) - 1
		for i := range relLines {
			relLines[i] += lineBias
		}
		if len(relLines) > 0 {
			return fmt.Sprintf(" at lines %s; include more surrounding context lines", formatLineNumbers(relLines, count))
		}
	}
	return matchFailureHint(slice, old, tier, count, false)
}

func applyPatchHunk(content string, h PatchHunk, cursorLine int) (updated string, nextCursor int, errMsg string) {
	spans := splitLineSpans(content)
	commit := func(start, end int, tier string) (string, int, string) {
		next := applyMatchAt(content, start, end, h.Old, h.New, tier)
		delta := len(next) - len(content)
		afterEnd := end + delta
		return next, max(0, lineNumberAt(next, afterEnd)-1), ""
	}

	if len(h.Context) > 0 {
		res := resolveAnchorChain(content, spans, h.Context, cursorLine, len(spans))
		if len(res.lines) == 0 && cursorLine > 0 {
			res = resolveAnchorChain(content, spans, h.Context, 0, len(spans))
		}
		if len(res.lines) == 0 {
			if ws, we, wtier, wc := findUniqueMatch(content, h.Old); wc == 1 {
				return commit(ws, we, wtier)
			}
			return "", 0, fmt.Sprintf("context anchor %q not found%s", res.missing, matchFailureHint(content, res.missing, "", 0, false))
		}
		if len(res.lines) == 1 {
			anchorLine := res.lines[0]
			anchorLabel := h.Context[len(h.Context)-1]
			hit := matchWithinAnchor(content, spans, anchorLine, h.Old)
			if hit.count == 1 {
				return commit(hit.start, hit.end, hit.tier)
			}
			if hit.count == 0 {
				if ws, we, wtier, wc := findUniqueMatch(content, h.Old); wc == 1 {
					return commit(ws, we, wtier)
				}
			}
			return "", 0, fmt.Sprintf("old text after anchor %q (line %d) matched %d times (must match exactly once)%s",
				anchorLabel, anchorLine+1, hit.count, shiftedFailureHint(content, hit.base, content[hit.base:], h.Old, hit.tier, hit.count))
		}
		// Multiple anchor lines matched; succeed only if exactly one anchored scope uniquely matches old.
		var uniqueHits []sliceHit
		for _, aLine := range res.lines {
			scopeEnd := scopeEndLine(content, spans, aLine)
			bStart, bEnd := lineRangeBytes(content, spans, aLine, scopeEnd)
			if bStart >= bEnd {
				continue
			}
			s, e, tier, count := findUniqueMatch(content[bStart:bEnd], h.Old)
			if count == 1 {
				uniqueHits = append(uniqueHits, sliceHit{start: bStart + s, end: bStart + e, tier: tier, count: 1})
			} else if count > 1 {
				uniqueHits = append(uniqueHits, sliceHit{count: count}, sliceHit{count: count})
			}
		}
		if len(uniqueHits) == 1 && uniqueHits[0].count == 1 {
			return commit(uniqueHits[0].start, uniqueHits[0].end, uniqueHits[0].tier)
		}
		oneBased := make([]int, 0, min(len(res.lines), 5))
		for i := 0; i < len(res.lines) && i < 5; i++ {
			oneBased = append(oneBased, res.lines[i]+1)
		}
		return "", 0, fmt.Sprintf("context anchor %q matched %d times at lines %s; stack an outer @@ header to disambiguate",
			res.ambiguous, len(res.lines), formatLineNumbers(oneBased, len(res.lines)))
	}

	start, end, tier, count := findUniqueMatch(content, h.Old)
	if count == 1 {
		return commit(start, end, tier)
	}
	if count > 1 && h.EOF {
		oldLines := strings.Count(strings.TrimSuffix(strings.ReplaceAll(h.Old, "\r\n", "\n"), "\n"), "\n") + 1
		effectiveLines := len(spans)
		if effectiveLines > 0 && spans[effectiveLines-1].start == spans[effectiveLines-1].end {
			effectiveLines--
		}
		tailStart := max(0, effectiveLines-oldLines)
		bStart, bEnd := lineRangeBytes(content, spans, tailStart, len(spans))
		if ts, te, ttier, tc := findUniqueMatch(content[bStart:bEnd], h.Old); tc == 1 {
			return commit(bStart+ts, bStart+te, ttier)
		}
	}
	if count > 1 && h.StartLine > 0 {
		const maxLineDrift = 5
		lines := findMatchLines(content, h.Old, tier, count)
		nearLine := 0
		nearCount := 0
		for _, ln := range lines {
			diff := ln - h.StartLine
			if diff < 0 {
				diff = -diff
			}
			if diff <= maxLineDrift {
				nearLine = ln
				nearCount++
			}
		}
		if nearCount == 1 {
			oldLines := strings.Count(strings.TrimSuffix(strings.ReplaceAll(h.Old, "\r\n", "\n"), "\n"), "\n") + 1
			from := max(0, nearLine-1)
			to := min(len(spans), from+oldLines)
			bStart, bEnd := lineRangeBytes(content, spans, from, to)
			if ns, ne, ntier, nc := findUniqueMatch(content[bStart:bEnd], h.Old); nc == 1 {
				return commit(bStart+ns, bStart+ne, ntier)
			}
		}
	}
	return "", 0, fmt.Sprintf("old text matched %d times (must match exactly once)%s", count, buildMissHint(content, h.Old, h.New, tier, count, false))
}
