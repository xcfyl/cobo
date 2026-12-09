package workspace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"cobo.local/agent/internal/agent"
)

const (
	maxImageReadBytes = 5 << 20
	maxStampBytes     = 4 << 20
	maxFullScanBytes  = 16 << 20
	maxReadBodyBytes  = 22000
	binarySniffBytes  = 8 << 10
)

var errBinaryFile = errors.New("file is not text")

type fileStamp struct {
	hash [32]byte
	size int64
}

type extraRoot struct {
	prefix   string
	resolved string
	root     *os.Root
}

// ReadFileResult carries the formatted text (or image placeholder) and any
// multimodal attachments produced by Workspace.ReadFile.
type ReadFileResult struct {
	Text        string
	Attachments []agent.Attachment
}

// EditOptions configures Workspace.EditWithOptions.
type EditOptions struct {
	Path        string
	Old         string
	New         string
	Create      bool
	Overwrite   bool
	ReplaceAll  bool
	RequireRead bool
}

// Workspace scopes file and command operations to one directory opened via os.Root.
type Workspace struct {
	root       *os.Root
	dir        string
	rootsMu    sync.RWMutex
	spillRoot  *os.Root
	extraRoots []extraRoot
	stampMu    sync.Mutex
	readStamps map[string]fileStamp
	preRead    map[string]bool
}

func Open(dir string) (*Workspace, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Workspace{root: root, dir: dir, readStamps: make(map[string]fileStamp)}, nil
}

// SetSpillDir configures the read-only root backing @spill/<name> paths in ReadFile.
func (w *Workspace) SetSpillDir(dir string) error {
	trimmed := strings.TrimSpace(dir)
	var next *os.Root
	if trimmed != "" {
		if err := os.MkdirAll(trimmed, 0700); err != nil {
			return err
		}
		r, err := os.OpenRoot(trimmed)
		if err != nil {
			return err
		}
		next = r
	}
	w.rootsMu.Lock()
	prev := w.spillRoot
	w.spillRoot = next
	w.rootsMu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
	return nil
}

// SetExtraReadDirs configures optional read-only external directory roots
// accessible via absolute paths in ReadFile (best-effort; invalid dirs are skipped).
func (w *Workspace) SetExtraReadDirs(dirs []string) {
	opened := make([]extraRoot, 0, len(dirs))
	seen := make(map[string]bool, len(dirs))
	for _, raw := range dirs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		if seen[abs] {
			continue
		}
		r, err := os.OpenRoot(abs)
		if err != nil {
			continue
		}
		resolved := abs
		if eval, err := filepath.EvalSymlinks(abs); err == nil {
			resolved = filepath.Clean(eval)
		}
		seen[abs] = true
		opened = append(opened, extraRoot{
			prefix:   abs,
			resolved: resolved,
			root:     r,
		})
	}
	sort.Slice(opened, func(i, j int) bool {
		return len(opened[i].prefix) > len(opened[j].prefix)
	})
	w.rootsMu.Lock()
	prev := w.extraRoots
	w.extraRoots = opened
	w.rootsMu.Unlock()
	for _, er := range prev {
		if er.root != nil {
			_ = er.root.Close()
		}
	}
}

func (w *Workspace) recordStamp(clean string, data []byte) {
	w.recordStampHash(clean, sha256.Sum256(data), int64(len(data)))
}

func (w *Workspace) recordStampHash(clean string, sum [32]byte, size int64) {
	w.stampMu.Lock()
	defer w.stampMu.Unlock()
	if w.readStamps == nil {
		w.readStamps = make(map[string]fileStamp)
	}
	w.readStamps[clean] = fileStamp{hash: sum, size: size}
}

// MarkRead seeds paths known to have been read or written earlier in the same
// durable session (e.g. before an approval pause, daemon restart, or prior run)
// so RequireRead allows edits without forging a current-run staleness hash.
func (w *Workspace) MarkRead(paths ...string) {
	w.stampMu.Lock()
	defer w.stampMu.Unlock()
	if w.preRead == nil {
		w.preRead = make(map[string]bool, len(paths))
	}
	for _, p := range paths {
		if clean, err := CleanPath(strings.TrimSpace(p)); err == nil {
			w.preRead[clean] = true
		}
	}
}

func (w *Workspace) hasStamp(clean string) bool {
	w.stampMu.Lock()
	defer w.stampMu.Unlock()
	if _, ok := w.readStamps[clean]; ok {
		return true
	}
	return w.preRead[clean]
}

func (w *Workspace) clearStamp(clean string) {
	w.stampMu.Lock()
	defer w.stampMu.Unlock()
	delete(w.readStamps, clean)
	delete(w.preRead, clean)
}

func (w *Workspace) checkStale(clean string, current []byte) error {
	w.stampMu.Lock()
	stamp, ok := w.readStamps[clean]
	w.stampMu.Unlock()
	if !ok {
		return nil
	}
	if sha256.Sum256(current) != stamp.hash || int64(len(current)) != stamp.size {
		return fmt.Errorf("stale read: %s was modified externally since it was last read; call read_file to inspect the latest contents before editing", clean)
	}
	return nil
}

func (w *Workspace) Close() error {
	w.rootsMu.Lock()
	spill := w.spillRoot
	extras := w.extraRoots
	w.spillRoot = nil
	w.extraRoots = nil
	w.rootsMu.Unlock()

	var firstErr error
	if spill != nil {
		if err := spill.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, er := range extras {
		if er.root != nil {
			if err := er.root.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if err := w.root.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (w *Workspace) Dir() string    { return w.dir }
func (w *Workspace) Root() *os.Root { return w.root }

// CleanPath validates and normalizes a workspace-relative path, rejecting
// paths outside the workspace or inside .git metadata.
func CleanPath(name string) (string, error) {
	if name == "" || !filepath.IsLocal(name) {
		return "", errors.New("path must be relative to the workspace")
	}
	name = filepath.Clean(name)
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		if part == ".git" {
			return "", errors.New("Git metadata is outside the file tool scope")
		}
	}
	return name, nil
}

func (w *Workspace) Read(name string, maxBytes int64) ([]byte, error) {
	clean, err := CleanPath(name)
	if err != nil {
		return nil, err
	}
	f, err := w.root.OpenFile(clean, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, errors.New("expected a regular file within the size limit")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds size limit")
	}
	return data, err
}

func imageMimeType(name string) (string, bool) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".webp":
		return "image/webp", true
	case ".gif":
		return "image/gif", true
	default:
		return "", false
	}
}

func relUnderPrefix(prefix, abs string) (string, bool) {
	if prefix == "" {
		return "", false
	}
	rel, err := filepath.Rel(prefix, abs)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", false
	}
	return filepath.Clean(rel), true
}

func (w *Workspace) openForRead(name string) (f *os.File, rel string, isWorkspace bool, err error) {
	if strings.HasPrefix(name, "@spill/") {
		sub := strings.TrimPrefix(name, "@spill/")
		if sub == "" || !filepath.IsLocal(sub) {
			return nil, "", false, errors.New("invalid spill path")
		}
		sub = filepath.Clean(sub)
		w.rootsMu.RLock()
		defer w.rootsMu.RUnlock()
		if w.spillRoot == nil {
			return nil, "", false, errors.New("spill directory is not configured")
		}
		file, err := w.spillRoot.OpenFile(sub, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, "", false, err
		}
		return file, sub, false, nil
	}
	if filepath.IsAbs(name) {
		abs := filepath.Clean(name)
		w.rootsMu.RLock()
		defer w.rootsMu.RUnlock()
		for _, er := range w.extraRoots {
			if sub, ok := relUnderPrefix(er.prefix, abs); ok {
				file, err := er.root.OpenFile(sub, os.O_RDONLY|syscall.O_NONBLOCK, 0)
				if err != nil {
					return nil, "", false, err
				}
				return file, sub, false, nil
			}
			if er.resolved != er.prefix {
				if sub, ok := relUnderPrefix(er.resolved, abs); ok {
					file, err := er.root.OpenFile(sub, os.O_RDONLY|syscall.O_NONBLOCK, 0)
					if err != nil {
						return nil, "", false, err
					}
					return file, sub, false, nil
				}
			}
		}
		return nil, "", false, errors.New("path must be relative to the workspace")
	}
	clean, err := CleanPath(name)
	if err != nil {
		return nil, "", false, err
	}
	file, err := w.root.OpenFile(clean, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", false, err
	}
	return file, clean, true, nil
}

type sniffHashReader struct {
	r         io.Reader
	bytesRead int64
	hasher    hash.Hash
	hashLimit int64
	hashDrop  bool
}

func newSniffHashReader(r io.Reader, wantHash bool, hashLimit int64) *sniffHashReader {
	sr := &sniffHashReader{r: r, hashLimit: hashLimit}
	if wantHash {
		sr.hasher = sha256.New()
	}
	return sr
}

func (s *sniffHashReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		if s.bytesRead < binarySniffBytes {
			checkLen := int(min(int64(n), binarySniffBytes-s.bytesRead))
			if bytes.IndexByte(p[:checkLen], 0) >= 0 {
				return 0, errBinaryFile
			}
		}
		s.bytesRead += int64(n)
		if s.hasher != nil && !s.hashDrop {
			if s.bytesRead <= s.hashLimit {
				_, _ = s.hasher.Write(p[:n])
			} else {
				s.hashDrop = true
				s.hasher = nil
			}
		}
	}
	return n, err
}

func (s *sniffHashReader) hashValid() bool {
	return s.hasher != nil && !s.hashDrop
}

func (s *sniffHashReader) sum() [32]byte {
	var out [32]byte
	if s.hasher != nil {
		copy(out[:], s.hasher.Sum(nil))
	}
	return out
}

func readLineBounded(br *bufio.Reader, captureLimit int) (line []byte, lineTruncated bool, eof bool, err error) {
	var total int
	for {
		chunk, rerr := br.ReadSlice('\n')
		if len(chunk) > 0 {
			total += len(chunk)
			data := chunk
			if rerr == nil && len(data) > 0 && data[len(data)-1] == '\n' {
				data = data[:len(data)-1]
			}
			if captureLimit > 0 && len(data) > 0 {
				if len(line) < captureLimit {
					take := min(len(data), captureLimit-len(line))
					line = append(line, data[:take]...)
					if take < len(data) {
						lineTruncated = true
					}
				} else {
					lineTruncated = true
				}
			}
		}
		if rerr == nil {
			return line, lineTruncated, false, nil
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(rerr, io.EOF) {
			if total == 0 {
				return nil, false, true, nil
			}
			return line, lineTruncated, false, nil
		}
		return nil, false, false, rerr
	}
}

func (w *Workspace) ReadLines(name string, start, end int) (string, error) {
	res, err := w.ReadFile(name, start, end, 0)
	if err != nil {
		return "", err
	}
	return res.Text, nil
}

// ReadFile reads a workspace file, @spill/<id>.log file, or a file inside configured
// extra read-only directories. Images (<=5 MiB) are returned as base64 attachments;
// text files are streamed line-by-line with a structured header and truncation hint.
func (w *Workspace) ReadFile(name string, start, end, tail int) (ReadFileResult, error) {
	f, rel, isWorkspace, err := w.openForRead(name)
	if err != nil {
		return ReadFileResult{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return ReadFileResult{}, err
	}
	if !info.Mode().IsRegular() {
		return ReadFileResult{}, errors.New("expected a regular file")
	}

	if mime, ok := imageMimeType(rel); ok {
		if info.Size() > maxImageReadBytes {
			return ReadFileResult{}, errors.New("image file exceeds 5 MiB limit")
		}
		data, err := io.ReadAll(io.LimitReader(f, maxImageReadBytes+1))
		if err != nil {
			return ReadFileResult{}, err
		}
		if int64(len(data)) > maxImageReadBytes {
			return ReadFileResult{}, errors.New("image file exceeds 5 MiB limit")
		}
		return ReadFileResult{
			Text: fmt.Sprintf("[image: %s | %s | %d bytes]", name, mime, len(data)),
			Attachments: []agent.Attachment{{
				Kind:     "image",
				Path:     name,
				MimeType: mime,
				Data:     base64.StdEncoding.EncodeToString(data),
			}},
		}, nil
	}

	if tail > 0 {
		return w.readFileTail(f, name, rel, isWorkspace, info.Size(), tail)
	}

	start = max(1, start)
	if end == 0 {
		end = start + 199
	}
	if end < start {
		return ReadFileResult{}, errors.New("no lines in requested range")
	}

	wantHash := isWorkspace && info.Size() <= maxStampBytes
	sr := newSniffHashReader(f, wantHash, maxStampBytes)
	br := bufio.NewReaderSize(sr, 32<<10)

	var body strings.Builder
	first, last := 0, 0
	totalLines := 0
	byteCapHit := false
	totalCapped := false

	for {
		nextLine := totalLines + 1
		inRange := nextLine >= start && nextLine <= end && !byteCapHit
		captureLimit := 0
		var prefix string
		rem := 0
		if inRange {
			prefix = fmt.Sprintf("%d  ", nextLine)
			rem = maxReadBodyBytes - body.Len() - len(prefix) - 1
			if first == 0 {
				captureLimit = max(1, maxReadBodyBytes-len(prefix))
			} else if rem > 0 {
				captureLimit = rem + 1
			} else {
				byteCapHit = true
				inRange = false
			}
		}

		line, lineTrunc, eof, rerr := readLineBounded(br, captureLimit)
		if rerr != nil {
			return ReadFileResult{}, rerr
		}
		if eof {
			break
		}
		totalLines = nextLine

		if inRange {
			if first == 0 {
				if lineTrunc || len(line) > maxReadBodyBytes-len(prefix)-1 {
					cut := max(0, maxReadBodyBytes-len(prefix)-len("…\n"))
					if cut < len(line) {
						line = trimIncompleteUTF8End(line[:cut])
					}
					body.WriteString(prefix)
					body.WriteString(strings.ToValidUTF8(string(line), "\uFFFD"))
					body.WriteString("…\n")
					byteCapHit = true
				} else {
					body.WriteString(prefix)
					body.Write(line)
					body.WriteByte('\n')
				}
				first, last = nextLine, nextLine
			} else if lineTrunc || len(line) > rem {
				byteCapHit = true
			} else {
				body.WriteString(prefix)
				body.Write(line)
				body.WriteByte('\n')
				last = nextLine
			}
		}

		if (totalLines >= end || byteCapHit) && sr.bytesRead > maxFullScanBytes {
			totalCapped = true
			break
		}
	}

	if !totalCapped && isWorkspace && sr.hashValid() {
		w.recordStampHash(rel, sr.sum(), sr.bytesRead)
	}
	if totalLines == 0 {
		return ReadFileResult{
			Text: fmt.Sprintf("[file: %s | lines 0-0 of 0 | truncated: no]\n", name),
		}, nil
	}
	if first == 0 {
		return ReadFileResult{}, errors.New("no lines in requested range")
	}

	return ReadFileResult{
		Text: formatReadOutput(name, first, last, totalLines, totalCapped, byteCapHit, body.String()),
	}, nil
}

func (w *Workspace) readFileTail(f *os.File, name, rel string, isWorkspace bool, size int64, tail int) (ReadFileResult, error) {
	if size <= maxFullScanBytes {
		wantHash := isWorkspace && size <= maxStampBytes
		sr := newSniffHashReader(f, wantHash, maxStampBytes)
		br := bufio.NewReaderSize(sr, 32<<10)
		totalLines := 0
		for {
			_, _, eof, err := readLineBounded(br, 0)
			if err != nil {
				return ReadFileResult{}, err
			}
			if eof {
				break
			}
			totalLines++
		}
		if isWorkspace && sr.hashValid() {
			w.recordStampHash(rel, sr.sum(), sr.bytesRead)
		}
		if totalLines == 0 {
			return ReadFileResult{
				Text: fmt.Sprintf("[file: %s | lines 0-0 of 0 | truncated: no]\n", name),
			}, nil
		}
		start := max(1, totalLines-tail+1)
		end := totalLines
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return ReadFileResult{}, err
		}
		br = bufio.NewReaderSize(f, 32<<10)
		var body strings.Builder
		first, last := 0, 0
		byteCapHit := false
		for lineNum := 1; lineNum <= end; lineNum++ {
			inRange := lineNum >= start && !byteCapHit
			captureLimit := 0
			var prefix string
			rem := 0
			if inRange {
				prefix = fmt.Sprintf("%d  ", lineNum)
				rem = maxReadBodyBytes - body.Len() - len(prefix) - 1
				if first == 0 {
					captureLimit = max(1, maxReadBodyBytes-len(prefix))
				} else if rem > 0 {
					captureLimit = rem + 1
				} else {
					byteCapHit = true
					break
				}
			}
			line, lineTrunc, eof, err := readLineBounded(br, captureLimit)
			if err != nil {
				return ReadFileResult{}, err
			}
			if eof {
				break
			}
			if !inRange {
				continue
			}
			if first == 0 {
				if lineTrunc || len(line) > maxReadBodyBytes-len(prefix)-1 {
					cut := max(0, maxReadBodyBytes-len(prefix)-len("…\n"))
					if cut < len(line) {
						line = trimIncompleteUTF8End(line[:cut])
					}
					body.WriteString(prefix)
					body.WriteString(strings.ToValidUTF8(string(line), "\uFFFD"))
					body.WriteString("…\n")
					byteCapHit = true
				} else {
					body.WriteString(prefix)
					body.Write(line)
					body.WriteByte('\n')
				}
				first, last = lineNum, lineNum
			} else if lineTrunc || len(line) > rem {
				byteCapHit = true
				break
			} else {
				body.WriteString(prefix)
				body.Write(line)
				body.WriteByte('\n')
				last = lineNum
			}
		}
		if first == 0 {
			return ReadFileResult{}, errors.New("no lines in requested range")
		}
		return ReadFileResult{
			Text: formatReadOutput(name, first, last, totalLines, false, byteCapHit, body.String()),
		}, nil
	}

	// File > 16 MiB: sniff header for NUL bytes, then seek near EOF so huge logs stay fast.
	sniff := make([]byte, binarySniffBytes)
	n, err := io.ReadFull(f, sniff)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return ReadFileResult{}, err
	}
	if bytes.IndexByte(sniff[:n], 0) >= 0 {
		return ReadFileResult{}, errBinaryFile
	}
	win := min(int64(maxFullScanBytes), max(int64(256<<10), int64(tail)*256))
	offset := max(int64(0), size-win)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ReadFileResult{}, err
	}
	br := bufio.NewReaderSize(f, 32<<10)
	if offset > 0 {
		if _, _, _, err := readLineBounded(br, 0); err != nil {
			return ReadFileResult{}, err
		}
	}
	ringCap := min(tail, 2000)
	ring := make([]string, 0, ringCap)
	for {
		line, lineTrunc, eof, err := readLineBounded(br, maxReadBodyBytes)
		if err != nil {
			return ReadFileResult{}, err
		}
		if eof {
			break
		}
		s := string(line)
		if lineTrunc {
			s = strings.ToValidUTF8(string(trimIncompleteUTF8End(line)), "\uFFFD") + "…"
		}
		if len(ring) < ringCap {
			ring = append(ring, s)
		} else {
			copy(ring, ring[1:])
			ring[ringCap-1] = s
		}
	}
	var body strings.Builder
	byteCapHit := false
	shown := 0
	for i, s := range ring {
		prefix := fmt.Sprintf("%d  ", i+1)
		if body.Len()+len(prefix)+len(s)+1 > maxReadBodyBytes {
			if shown == 0 {
				cut := max(0, maxReadBodyBytes-len(prefix)-len("…\n"))
				body.WriteString(prefix)
				body.WriteString(strings.ToValidUTF8(string(trimIncompleteUTF8End([]byte(s[:min(cut, len(s))]))), "\uFFFD"))
				body.WriteString("…\n")
				shown = 1
			}
			byteCapHit = true
			break
		}
		body.WriteString(prefix)
		body.WriteString(s)
		body.WriteByte('\n')
		shown++
	}
	var out strings.Builder
	fmt.Fprintf(&out, "[file: %s | lines 1-%d of %d+ (tail window) | truncated: yes]\n", name, shown, len(ring))
	out.WriteString(body.String())
	if byteCapHit {
		fmt.Fprintf(&out, "[use read_file with start=%d to read more]\n", shown+1)
	}
	return ReadFileResult{Text: out.String()}, nil
}

func formatReadOutput(name string, first, last, totalLines int, totalCapped, byteCapHit bool, body string) string {
	truncated := byteCapHit || totalCapped || last < totalLines
	truncStr := "no"
	if truncated {
		truncStr = "yes"
	}
	totalStr := strconv.Itoa(totalLines)
	if totalCapped {
		totalStr += "+"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "[file: %s | lines %d-%d of %s | truncated: %s]\n", name, first, last, totalStr, truncStr)
	out.WriteString(body)
	if truncated {
		if last < totalLines || totalCapped {
			fmt.Fprintf(&out, "[use read_file with start=%d to read more]\n", last+1)
		} else {
			fmt.Fprintf(&out, "[line %d truncated at %d-byte limit]\n", last, maxReadBodyBytes)
		}
	}
	return out.String()
}

func (w *Workspace) ListFiles(ctx context.Context, dir string) (string, error) {
	return w.ListFilesWithDepth(ctx, dir, 0)
}

// ListFilesWithDepth lists regular files under dir while respecting hardcoded
// ignore directories and .gitignore rules. maxDepth <= 0 means unlimited depth.
func (w *Workspace) ListFilesWithDepth(ctx context.Context, dir string, maxDepth int) (string, error) {
	if dir == "" {
		dir = "."
	}
	clean, err := CleanPath(dir)
	if err != nil {
		return "", err
	}
	cleanSlash := filepath.ToSlash(clean)
	rules := loadGitignore(w)

	var out strings.Builder
	count := 0
	err = fs.WalkDir(w.root.FS(), cleanSlash, func(name string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if name == cleanSlash {
				return err
			}
			return nil
		}
		rel := name
		if cleanSlash != "." {
			if name == cleanSlash {
				rel = "."
			} else {
				rel = strings.TrimPrefix(name, cleanSlash+"/")
			}
		}
		depth := 0
		if rel != "." {
			depth = strings.Count(rel, "/") + 1
		}
		if e.IsDir() {
			if name != "." {
				switch e.Name() {
				case ".git", "node_modules", ".venv", "vendor", "dist", "target":
					return fs.SkipDir
				}
				if isIgnored(rules, name, true) {
					return fs.SkipDir
				}
			}
			if maxDepth > 0 && name != cleanSlash && depth >= maxDepth {
				return fs.SkipDir
			}
			return nil
		}
		if maxDepth > 0 && depth > maxDepth {
			return nil
		}
		if isIgnored(rules, name, false) {
			return nil
		}
		if count >= 500 || out.Len() > 20000 {
			out.WriteString("[file list truncated]\n")
			return fs.SkipAll
		}
		out.WriteString(name)
		out.WriteByte('\n')
		count++
		return nil
	})
	if err != nil {
		return "", err
	}
	if out.Len() == 0 {
		return "No files found.", nil
	}
	return out.String(), nil
}

func (w *Workspace) Search(ctx context.Context, dir, pattern string) (string, error) {
	return w.SearchWithOptions(ctx, SearchOptions{Path: dir, Pattern: pattern})
}

func (w *Workspace) Edit(ctx context.Context, name, old, replacement string, create bool) (string, error) {
	return w.EditWithOptions(ctx, EditOptions{
		Path:        name,
		Old:         old,
		New:         replacement,
		Create:      create,
		RequireRead: false,
	})
}

func (w *Workspace) EditWithOptions(ctx context.Context, opts EditOptions) (string, error) {
	name, err := CleanPath(opts.Path)
	if err != nil {
		return "", err
	}
	if opts.Create && opts.Overwrite {
		return "", errors.New("create and overwrite cannot both be set")
	}
	if len(opts.New) > 1<<20 {
		return "", errors.New("replacement exceeds file size limit")
	}
	info, err := w.root.Lstat(name)
	var before []byte
	perm := fs.FileMode(0644)
	after := opts.New
	isNewFile := false
	casReplace := false

	switch {
	case opts.Create:
		if opts.Old != "" {
			return "", errors.New("create requires a missing file and an empty old value (omit old when creating a new file)")
		}
		if !errors.Is(err, fs.ErrNotExist) {
			if err == nil {
				return "", fmt.Errorf("create requires a missing file: %s already exists (pass old/new to edit, or set overwrite=true)", name)
			}
			return "", err
		}
		if dir := filepath.Dir(name); dir != "." {
			if err := w.root.MkdirAll(dir, 0755); err != nil {
				return "", err
			}
		}
		isNewFile = true

	case opts.Overwrite:
		if errors.Is(err, fs.ErrNotExist) {
			if dir := filepath.Dir(name); dir != "." {
				if err := w.root.MkdirAll(dir, 0755); err != nil {
					return "", err
				}
			}
			isNewFile = true
		} else if err != nil {
			return "", err
		} else if !info.Mode().IsRegular() {
			return "", errors.New("overwrite requires a regular file")
		} else {
			perm = info.Mode().Perm()
			if raw, rerr := w.Read(name, 1<<20); rerr == nil {
				before = raw
			}
		}

	default:
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() || opts.Old == "" {
			return "", errors.New("edit requires a regular file and non-empty old text")
		}
		if opts.RequireRead && !w.hasStamp(name) {
			return "", fmt.Errorf("read before edit: call read_file on %s before editing it", name)
		}
		perm = info.Mode().Perm()
		before, err = w.Read(name, 1<<20)
		if err != nil {
			return "", err
		}
		if err := w.checkStale(name, before); err != nil {
			return "", err
		}
		beforeStr := string(before)
		if opts.ReplaceAll {
			count := strings.Count(beforeStr, opts.Old)
			if count == 0 {
				return "", fmt.Errorf("old text must match at least once%s", matchFailureHint(beforeStr, opts.Old, "", 0, false))
			}
			after = strings.ReplaceAll(beforeStr, opts.Old, opts.New)
		} else {
			updated, tier, count := applyUniqueMatch(beforeStr, opts.Old, opts.New)
			if count != 1 {
				return "", fmt.Errorf("old text must match exactly once (matched %d times)%s", count, matchFailureHint(beforeStr, opts.Old, tier, count, true))
			}
			after = updated
		}
		if len(after) > 1<<20 {
			return "", errors.New("edited file exceeds size limit")
		}
		casReplace = true
	}

	if perm == 0 {
		perm = 0644
	}
	tmp := filepath.Join(filepath.Dir(name), ".cobo-"+agent.ID())
	f, err := w.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return "", err
	}
	defer w.root.Remove(tmp)
	if _, err := f.WriteString(after); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch {
	case isNewFile:
		if err := w.root.Link(tmp, name); err != nil {
			return "", err
		}
	case casReplace:
		current, err := w.Read(name, 1<<20)
		if err != nil {
			return "", err
		}
		if !bytes.Equal(current, before) {
			return "", errors.New("file changed while preparing edit; reread it")
		}
		if err := w.root.Rename(tmp, name); err != nil {
			return "", err
		}
	default:
		if err := w.root.Rename(tmp, name); err != nil {
			return "", err
		}
	}
	w.recordStamp(name, []byte(after))
	diff := compactUnifiedDiff(name, string(before), after, 40)
	if diff == "" {
		return "Updated " + name, nil
	}
	return "Updated " + name + "\n" + diff, nil
}

type lineSpan struct {
	start   int
	textEnd int
	end     int
	eol     string
}

func splitLineSpans(s string) []lineSpan {
	if s == "" {
		return nil
	}
	var spans []lineSpan
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			textEnd := i
			eol := "\n"
			if i > start && s[i-1] == '\r' {
				textEnd = i - 1
				eol = "\r\n"
			}
			spans = append(spans, lineSpan{start: start, textEnd: textEnd, end: i + 1, eol: eol})
			start = i + 1
		}
	}
	if start < len(s) {
		spans = append(spans, lineSpan{start: start, textEnd: len(s), end: len(s), eol: ""})
	}
	return spans
}

func normalizeTrailingWS(s string) (norm string, strippedEnd bool) {
	lf := strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(lf, "\n")
	if len(lines) > 0 && !strings.HasSuffix(lf, "\n") {
		last := lines[len(lines)-1]
		if len(strings.TrimRight(last, " \t")) < len(last) {
			strippedEnd = true
		}
	}
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.Join(lines, "\n"), strippedEnd
}

// findUniqueMatch locates old inside content using 3 deterministic tiers:
//  1. "exact": exact substring match
//  2. "whitespace": CRLF->LF and stripped trailing horizontal whitespace per line
//  3. "indent": contiguous trimmed-line block match (requires >=1 non-empty line)
//
// If a higher tier finds multiple (>1) matches, it stops immediately and reports
// that ambiguity rather than falling through to a looser tier.
func findUniqueMatch(content, old string) (start, end int, tier string, count int) {
	if old == "" {
		return 0, 0, "", 0
	}

	// Tier 1: exact substring match.
	if c := strings.Count(content, old); c > 0 {
		if c == 1 {
			idx := strings.Index(content, old)
			return idx, idx + len(old), "exact", 1
		}
		return 0, 0, "exact", c
	}

	spans := splitLineSpans(content)
	if len(spans) == 0 {
		return 0, 0, "", 0
	}

	// Tier 2: normalized line endings (\r\n -> \n) + stripped trailing spaces/tabs per line.
	normOld, oldStrippedEnd := normalizeTrailingWS(old)
	if strings.TrimSpace(normOld) != "" {
		normBytes := make([]byte, 0, len(content))
		normStart := make([]int, 0, len(content))
		normEnd := make([]int, 0, len(content))
		for _, sp := range spans {
			raw := content[sp.start:sp.textEnd]
			trimmed := strings.TrimRight(raw, " \t")
			for j := 0; j < len(trimmed); j++ {
				normBytes = append(normBytes, trimmed[j])
				normStart = append(normStart, sp.start+j)
				normEnd = append(normEnd, sp.start+j+1)
			}
			if sp.eol != "" {
				nlStart := sp.textEnd
				if len(trimmed) == 0 {
					nlStart = sp.start
				}
				normBytes = append(normBytes, '\n')
				normStart = append(normStart, nlStart)
				normEnd = append(normEnd, sp.end)
			}
		}
		normContent := string(normBytes)
		var matchIdx int
		matches := 0
		searchFrom := 0
		for searchFrom <= len(normContent)-len(normOld) {
			pos := strings.Index(normContent[searchFrom:], normOld)
			if pos < 0 {
				break
			}
			idx := searchFrom + pos
			endIdx := idx + len(normOld)
			if oldStrippedEnd && endIdx < len(normContent) && normContent[endIdx] != '\n' {
				searchFrom = idx + 1
				continue
			}
			matchIdx = idx
			matches++
			searchFrom = endIdx
		}
		if matches == 1 {
			endIdx := matchIdx + len(normOld)
			origStart := normStart[matchIdx]
			origEnd := normEnd[endIdx-1]
			if normOld[len(normOld)-1] != '\n' && (endIdx == len(normContent) || normContent[endIdx] == '\n') {
				for origEnd < len(content) && (content[origEnd] == ' ' || content[origEnd] == '\t') {
					origEnd++
				}
			}
			return origStart, origEnd, "whitespace", 1
		}
		if matches > 1 {
			return 0, 0, "whitespace", matches
		}
	}

	// Tier 3: trimmed-line / indentation-agnostic contiguous block match.
	oldLF := strings.ReplaceAll(old, "\r\n", "\n")
	oldHasNL := strings.HasSuffix(oldLF, "\n")
	if oldHasNL {
		oldLF = strings.TrimSuffix(oldLF, "\n")
	}
	oldLines := strings.Split(oldLF, "\n")
	oldTrimmed := make([]string, len(oldLines))
	hasNonEmpty := false
	for i, l := range oldLines {
		t := strings.TrimSpace(l)
		oldTrimmed[i] = t
		if t != "" {
			hasNonEmpty = true
		}
	}
	if !hasNonEmpty || len(oldLines) > len(spans) {
		return 0, 0, "", 0
	}

	var matchStart, matchEnd int
	matches := 0
	for i := 0; i <= len(spans)-len(oldLines); i++ {
		ok := true
		for k := 0; k < len(oldLines); k++ {
			sp := spans[i+k]
			if strings.TrimSpace(content[sp.start:sp.textEnd]) != oldTrimmed[k] {
				ok = false
				break
			}
		}
		if ok {
			matchStart = spans[i].start
			last := spans[i+len(oldLines)-1]
			if oldHasNL {
				matchEnd = last.end
			} else {
				matchEnd = last.textEnd
			}
			matches++
		}
	}
	if matches == 1 {
		return matchStart, matchEnd, "indent", 1
	}
	if matches > 1 {
		return 0, 0, "indent", matches
	}
	return 0, 0, "", 0
}

func leadingWS(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return s[:i]
}

func commonLeadingWS(lines []string) string {
	var common string
	set := false
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		ws := leadingWS(l)
		if !set {
			common = ws
			set = true
			continue
		}
		n := min(len(common), len(ws))
		i := 0
		for i < n && common[i] == ws[i] {
			i++
		}
		common = common[:i]
	}
	return common
}

func adjustIndent(matched, old, replacement string) string {
	if replacement == "" {
		return ""
	}
	matchedLF := strings.ReplaceAll(matched, "\r\n", "\n")
	oldLF := strings.ReplaceAll(old, "\r\n", "\n")
	repLF := strings.ReplaceAll(replacement, "\r\n", "\n")

	fileIndent := commonLeadingWS(strings.Split(strings.TrimSuffix(matchedLF, "\n"), "\n"))
	oldIndent := commonLeadingWS(strings.Split(strings.TrimSuffix(oldLF, "\n"), "\n"))
	if fileIndent == oldIndent {
		return replacement
	}

	repHasNL := strings.HasSuffix(repLF, "\n")
	if repHasNL {
		repLF = strings.TrimSuffix(repLF, "\n")
	}
	repLines := strings.Split(repLF, "\n")
	for i, l := range repLines {
		if strings.TrimSpace(l) == "" {
			repLines[i] = ""
			continue
		}
		if strings.HasPrefix(l, oldIndent) {
			repLines[i] = fileIndent + l[len(oldIndent):]
		}
	}
	out := strings.Join(repLines, "\n")
	if repHasNL {
		out += "\n"
	}
	return out
}

func applyMatchAt(content string, start, end int, old, replacement, tier string) string {
	matched := content[start:end]
	rep := replacement
	if tier == "indent" {
		rep = adjustIndent(matched, old, rep)
	}
	if (tier == "whitespace" || tier == "indent") && strings.Contains(matched, "\r\n") && !strings.Contains(rep, "\r\n") {
		rep = strings.ReplaceAll(rep, "\n", "\r\n")
	}
	return content[:start] + rep + content[end:]
}

func applyUniqueMatch(content, old, replacement string) (updated, tier string, count int) {
	start, end, tier, count := findUniqueMatch(content, old)
	if count != 1 {
		return "", tier, count
	}
	return applyMatchAt(content, start, end, old, replacement, tier), tier, 1
}

func lineNumberAt(content string, byteOffset int) int {
	if byteOffset <= 0 {
		return 1
	}
	if byteOffset > len(content) {
		byteOffset = len(content)
	}
	return 1 + strings.Count(content[:byteOffset], "\n")
}

func formatLineNumbers(lines []int, total int) string {
	parts := make([]string, len(lines))
	for i, n := range lines {
		parts[i] = strconv.Itoa(n)
	}
	s := strings.Join(parts, ", ")
	if total > len(lines) {
		s += fmt.Sprintf(" (+%d more)", total-len(lines))
	}
	return s
}

func findMatchLines(content, old, tier string, limit int) []int {
	if limit <= 0 || old == "" {
		return nil
	}
	var lines []int
	switch tier {
	case "exact":
		for off := 0; off <= len(content)-len(old) && len(lines) < limit; {
			pos := strings.Index(content[off:], old)
			if pos < 0 {
				break
			}
			idx := off + pos
			lines = append(lines, lineNumberAt(content, idx))
			off = idx + len(old)
		}
	case "whitespace":
		spans := splitLineSpans(content)
		normOld, oldStrippedEnd := normalizeTrailingWS(old)
		var normBytes []byte
		var normStart []int
		for _, sp := range spans {
			trimmed := strings.TrimRight(content[sp.start:sp.textEnd], " \t")
			for j := 0; j < len(trimmed); j++ {
				normBytes = append(normBytes, trimmed[j])
				normStart = append(normStart, sp.start+j)
			}
			if sp.eol != "" {
				nlStart := sp.textEnd
				if len(trimmed) == 0 {
					nlStart = sp.start
				}
				normBytes = append(normBytes, '\n')
				normStart = append(normStart, nlStart)
			}
		}
		normContent := string(normBytes)
		for off := 0; off <= len(normContent)-len(normOld) && len(lines) < limit; {
			pos := strings.Index(normContent[off:], normOld)
			if pos < 0 {
				break
			}
			idx := off + pos
			endIdx := idx + len(normOld)
			if oldStrippedEnd && endIdx < len(normContent) && normContent[endIdx] != '\n' {
				off = idx + 1
				continue
			}
			lines = append(lines, lineNumberAt(content, normStart[idx]))
			off = endIdx
		}
	case "indent":
		spans := splitLineSpans(content)
		oldLF := strings.TrimSuffix(strings.ReplaceAll(old, "\r\n", "\n"), "\n")
		oldLines := strings.Split(oldLF, "\n")
		for i, l := range oldLines {
			oldLines[i] = strings.TrimSpace(l)
		}
		for i := 0; i <= len(spans)-len(oldLines) && len(lines) < limit; i++ {
			ok := true
			for k := 0; k < len(oldLines); k++ {
				sp := spans[i+k]
				if strings.TrimSpace(content[sp.start:sp.textEnd]) != oldLines[k] {
					ok = false
					break
				}
			}
			if ok {
				lines = append(lines, i+1)
			}
		}
	}
	return lines
}

// matchFailureHint adds compact, actionable line guidance when old fails to
// match uniquely so the model can correct its next edit in one turn.
func matchFailureHint(content, old, tier string, count int, allowReplaceAll bool) string {
	if count > 1 {
		lines := findMatchLines(content, old, tier, 5)
		var b strings.Builder
		if len(lines) > 0 {
			fmt.Fprintf(&b, " at lines %s", formatLineNumbers(lines, count))
		}
		b.WriteString("; include more surrounding lines in old to match uniquely")
		if allowReplaceAll {
			b.WriteString(", or set replaceAll=true")
		}
		return b.String()
	}
	anchor := ""
	for _, line := range strings.Split(strings.ReplaceAll(old, "\r\n", "\n"), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			anchor = t
			break
		}
	}
	if anchor != "" {
		spans := splitLineSpans(content)
		var near []int
		total := 0
		for i, sp := range spans {
			if strings.Contains(strings.TrimSpace(content[sp.start:sp.textEnd]), anchor) {
				total++
				if len(near) < 3 {
					near = append(near, i+1)
				}
			}
		}
		if len(near) > 0 {
			preview := anchor
			if len(preview) > 60 {
				preview = string(trimIncompleteUTF8End([]byte(preview[:60]))) + "..."
			}
			return fmt.Sprintf("; nearest line matching %q: %s — call read_file and copy old verbatim", preview, formatLineNumbers(near, total))
		}
	}
	return "; call read_file and copy old verbatim"
}

type diffOp struct {
	kind byte // ' ', '-', '+'
	line string
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	lf := strings.ReplaceAll(s, "\r\n", "\n")
	lf = strings.TrimSuffix(lf, "\n")
	return strings.Split(lf, "\n")
}

func computeDiffOps(a, b []string) []diffOp {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	ops := make([]diffOp, 0, len(a)+len(b))
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{' ', a[i]})
	}

	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]
	n, m := len(midA), len(midB)
	if n == 0 {
		for _, l := range midB {
			ops = append(ops, diffOp{'+', l})
		}
	} else if m == 0 {
		for _, l := range midA {
			ops = append(ops, diffOp{'-', l})
		}
	} else if n*m <= 250000 {
		dp := make([]int, (n+1)*(m+1))
		stride := m + 1
		for i := n - 1; i >= 0; i-- {
			row := i * stride
			next := (i + 1) * stride
			for j := m - 1; j >= 0; j-- {
				if midA[i] == midB[j] {
					dp[row+j] = dp[next+j+1] + 1
				} else if dp[next+j] >= dp[row+j+1] {
					dp[row+j] = dp[next+j]
				} else {
					dp[row+j] = dp[row+j+1]
				}
			}
		}
		i, j := 0, 0
		for i < n && j < m {
			if midA[i] == midB[j] {
				ops = append(ops, diffOp{' ', midA[i]})
				i++
				j++
			} else if dp[(i+1)*stride+j] >= dp[i*stride+j+1] {
				ops = append(ops, diffOp{'-', midA[i]})
				i++
			} else {
				ops = append(ops, diffOp{'+', midB[j]})
				j++
			}
		}
		for ; i < n; i++ {
			ops = append(ops, diffOp{'-', midA[i]})
		}
		for ; j < m; j++ {
			ops = append(ops, diffOp{'+', midB[j]})
		}
	} else {
		for _, l := range midA {
			ops = append(ops, diffOp{'-', l})
		}
		for _, l := range midB {
			ops = append(ops, diffOp{'+', l})
		}
	}

	for i := len(a) - suffix; i < len(a); i++ {
		ops = append(ops, diffOp{' ', a[i]})
	}
	return ops
}

// compactUnifiedDiff builds a concise unified diff with +/-2 context lines,
// capped at maxLines total lines.
func compactUnifiedDiff(name, before, after string, maxLines int) string {
	if before == after || maxLines <= 0 {
		return ""
	}
	a := splitDiffLines(before)
	b := splitDiffLines(after)
	ops := computeDiffOps(a, b)

	const ctxLines = 2
	type hunkSpan struct{ start, end int }
	var hunks []hunkSpan
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		s := max(0, i-ctxLines)
		e := min(len(ops), i+ctxLines+1)
		if len(hunks) > 0 && s <= hunks[len(hunks)-1].end {
			if e > hunks[len(hunks)-1].end {
				hunks[len(hunks)-1].end = e
			}
		} else {
			hunks = append(hunks, hunkSpan{s, e})
		}
	}
	if len(hunks) == 0 {
		return ""
	}

	oldLineAt := make([]int, len(ops)+1)
	newLineAt := make([]int, len(ops)+1)
	ol, nl := 1, 1
	for i, op := range ops {
		oldLineAt[i] = ol
		newLineAt[i] = nl
		if op.kind != '+' {
			ol++
		}
		if op.kind != '-' {
			nl++
		}
	}
	oldLineAt[len(ops)] = ol
	newLineAt[len(ops)] = nl

	slash := filepath.ToSlash(name)
	oldHeader := "--- a/" + slash
	newHeader := "+++ b/" + slash
	if before == "" {
		oldHeader = "--- /dev/null"
	}
	if after == "" {
		newHeader = "+++ /dev/null"
	}
	lines := []string{oldHeader, newHeader}
	for _, h := range hunks {
		oldCount, newCount := 0, 0
		for i := h.start; i < h.end; i++ {
			if ops[i].kind != '+' {
				oldCount++
			}
			if ops[i].kind != '-' {
				newCount++
			}
		}
		oldStart := oldLineAt[h.start]
		newStart := newLineAt[h.start]
		if oldCount == 0 {
			oldStart = max(0, oldStart-1)
		}
		if newCount == 0 {
			newStart = max(0, newStart-1)
		}
		lines = append(lines, fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount))
		for i := h.start; i < h.end; i++ {
			lines = append(lines, string(ops[i].kind)+ops[i].line)
		}
	}

	if len(lines) > maxLines {
		keep := max(1, maxLines-1)
		rem := len(lines) - keep
		lines = append(lines[:keep], fmt.Sprintf("... [diff truncated, %d more lines]", rem))
	}
	return strings.Join(lines, "\n") + "\n"
}

func Diff(ctx context.Context, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	status, err := RunCommand(ctx, dir, "git", "status", "--short", "--", ".")
	if err != nil {
		return status, err
	}
	changes, err := RunCommand(ctx, dir, "git", "diff", "--no-ext-diff", "--no-textconv", "HEAD", "--", ".")
	if err != nil {
		// A repository without a first commit has no HEAD.
		changes, err = RunCommand(ctx, dir, "git", "diff", "--no-ext-diff", "--no-textconv", "--", ".")
	}
	return status + "\n" + changes, err
}
