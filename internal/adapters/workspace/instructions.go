package workspace

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	maxInstructionFileBytes  = 16 * 1024
	maxInstructionTotalBytes = 24 * 1024
)

var instructionFileNames = []string{
	"AGENTS.md",
	"CLAUDE.md",
	filepath.Join(".cobo", "AGENTS.md"),
}

type instructionCandidate struct {
	label string
	path  string
}

// DiscoverInstructions reads global (<homeDir>/AGENTS.md) and project
// instruction files (from the Git repository root, if inside a repo, down to
// workspaceDir, checking AGENTS.md, CLAUDE.md, and .cobo/AGENTS.md at each
// level). Duplicate paths/symlinks and duplicate file contents are skipped and
// total size is bounded.
func DiscoverInstructions(workspaceDir, homeDir string) string {
	ws, err := filepath.Abs(workspaceDir)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(ws); err == nil {
		ws = resolved
	}

	gitRoot := findGitRoot(ws)
	dirs := dirChain(gitRoot, ws)

	var candidates []instructionCandidate
	if homeDir != "" {
		candidates = append(candidates, instructionCandidate{
			label: "global/AGENTS.md",
			path:  filepath.Join(homeDir, "AGENTS.md"),
		})
	}
	base := ws
	if gitRoot != "" {
		base = gitRoot
	}
	for _, dir := range dirs {
		rel, err := filepath.Rel(base, dir)
		if err != nil {
			rel = "."
		}
		prefix := ""
		if rel != "." {
			prefix = filepath.ToSlash(rel) + "/"
		}
		for _, name := range instructionFileNames {
			candidates = append(candidates, instructionCandidate{
				label: prefix + filepath.ToSlash(name),
				path:  filepath.Join(dir, name),
			})
		}
	}

	var seenFiles []os.FileInfo
	seenContent := map[[32]byte]bool{}
	var sections []string
	totalBytes := 0
	omitted := false
	const truncMarker = "\n[instructions truncated]"

	for _, cand := range candidates {
		text, info, ok := readInstructionFile(cand.path, seenFiles)
		if !ok {
			continue
		}
		seenFiles = append(seenFiles, info)
		sum := sha256.Sum256([]byte(text))
		if seenContent[sum] {
			continue
		}
		seenContent[sum] = true

		header := fmt.Sprintf("--- %s ---\n", cand.label)
		remaining := maxInstructionTotalBytes - totalBytes
		if remaining <= len(header)+64 {
			omitted = true
			break
		}
		if len(header)+len(text) > remaining {
			avail := remaining - len(header) - len(truncMarker)
			if avail <= 0 {
				omitted = true
				break
			}
			trimmed := strings.TrimSuffix(text, truncMarker)
			if len(trimmed) > avail {
				trimmed = strings.ToValidUTF8(trimmed[:avail], "")
			}
			text = trimmed + truncMarker
			omitted = true
		}
		sections = append(sections, header+text)
		totalBytes += len(header) + len(text)
		if omitted {
			break
		}
	}

	if len(sections) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("Project and user instructions (workspace guidance):\n")
	for _, sec := range sections {
		out.WriteString(sec)
		out.WriteString("\n\n")
	}
	if omitted {
		out.WriteString("[additional project instructions omitted due to size limit]\n")
	}
	return strings.TrimRight(out.String(), "\n")
}

func findGitRoot(start string) string {
	dir := start
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func dirChain(root, target string) []string {
	if root == "" {
		return []string{target}
	}
	var reversed []string
	dir := target
	for {
		reversed = append(reversed, dir)
		if dir == root {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return []string{target}
		}
		dir = parent
	}
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	return reversed
}

func readInstructionFile(path string, seen []os.FileInfo) (string, os.FileInfo, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", nil, false
	}
	for _, prev := range seen {
		if os.SameFile(prev, info) {
			return "", nil, false
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxInstructionFileBytes+1))
	if err != nil || len(data) == 0 || bytes.Contains(data, []byte{0}) {
		return "", nil, false
	}
	truncated := len(data) > maxInstructionFileBytes
	if truncated {
		data = data[:maxInstructionFileBytes]
	}
	text := strings.ToValidUTF8(string(data), "")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil, false
	}
	if truncated {
		text += "\n[instructions truncated]"
	}
	return text, info, true
}
