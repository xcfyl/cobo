package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	gitSnapshotBudget = 5 * time.Second
	maxUntrackedBytes = 2 << 20
)

var snapshotTreeID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

type GitSnapshots struct {
	root, scope, dir, excludeFile string
	excluded                      []string
	lastTree                      string
	lastIndex                     os.FileInfo
}

// OpenGitSnapshots resolves the session scope without creating a repository.
// Git may discover a parent repository, but capture always uses the session path.
func OpenGitSnapshots(ctx context.Context, dir, home string) (*GitSnapshots, error) {
	if home == "" {
		return nil, nil
	}
	allowed, excluded, err := snapshotScope(dir, home)
	if err != nil || !allowed {
		return nil, err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("git"); err != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, gitSnapshotBudget)
	defer cancel()
	info, err := snapshotGit(ctx, dir, "", []string{"rev-parse", "--show-toplevel", "--path-format=absolute", "--git-path", "info/exclude"})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	root, exclude, ok := strings.Cut(strings.TrimSuffix(string(info), "\n"), "\n")
	if !ok || !filepath.IsAbs(root) || !pathWithin(dir, root) {
		return nil, fmt.Errorf("cannot resolve Git snapshot scope for %s", dir)
	}
	scope, err := filepath.Rel(root, dir)
	if err != nil {
		return nil, err
	}
	for i, path := range excluded {
		excluded[i] = filepath.Join(scope, path)
	}
	excluded = append(excluded, filepath.Join(scope, ".cobo"))
	// Keep Cobo's data out even when it lies inside the selected Git project.
	return &GitSnapshots{
		root: root, scope: scope, excluded: excluded, excludeFile: exclude,
		dir: filepath.Join(home, "snapshots", fmt.Sprintf("%x", sha256.Sum256([]byte(dir)))),
	}, nil
}

func snapshotGit(ctx context.Context, root, gitDir string, args []string, stdin ...string) ([]byte, error) {
	base := []string{"--literal-pathspecs", "-c", "core.fsmonitor=false", "-c", "core.autocrlf=false"}
	if gitDir != "" {
		base = append(base, "--git-dir="+gitDir, "--work-tree="+root)
	}
	cmd := NewCommand(ctx, root, "git", append(base, args...)...)
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0")
	if len(stdin) != 0 {
		cmd.Stdin = strings.NewReader(stdin[0])
	}
	var errout bounded
	cmd.Stderr = &errout
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("snapshot git %s: %w (%s)", args[0], err, strings.TrimSpace(errout.text()))
	}
	return out, nil
}

func (s *GitSnapshots) lock(ctx context.Context) (func(), error) {
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(s.dir, "cobo.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return func() { _ = file.Close() }, nil
		} else if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (s *GitSnapshots) capturePaths(ctx context.Context, seed bool) ([]string, []string, error) {
	args := []string{"ls-files", "-z", "--others", "--exclude-standard"}
	if info, err := os.Stat(s.excludeFile); err == nil && info.Mode().IsRegular() {
		args = append(args, "--exclude-from="+s.excludeFile)
	}
	var tracked, untracked []byte
	var trackedErr, untrackedErr error
	var scans sync.WaitGroup
	scans.Go(func() {
		untracked, untrackedErr = snapshotGit(ctx, s.root, s.dir, append(args, "--", s.scope))
	})
	scans.Go(func() {
		if seed {
			// Include existing tracked files even if they now match an ignore rule.
			tracked, trackedErr = snapshotGit(ctx, s.root, "", []string{"ls-files", "-z", "--cached", "--", s.scope})
			return
		}
		tracked, trackedErr = snapshotGit(ctx, s.root, s.dir, []string{"diff-files", "--name-only", "-z", "--", s.scope})
	})
	scans.Wait()
	if err := errors.Join(trackedErr, untrackedErr); err != nil {
		return nil, nil, err
	}
	var stage, drop []string
	seen := make(map[string]bool)
	for i, paths := range [][]byte{tracked, untracked} {
		for path := range bytes.SplitSeq(paths, []byte{0}) {
			name := strings.TrimSuffix(string(path), "/")
			if seen[name] || !s.includes(name) {
				continue
			}
			seen[name] = true
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			info, err := os.Lstat(filepath.Join(s.root, name))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, nil, err
			}
			if info == nil || !(info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
				if i == 0 {
					drop = append(drop, name)
				}
				continue
			}
			if i == 1 && info.Size() > maxUntrackedBytes {
				continue
			}
			stage = append(stage, name)
		}
	}
	return stage, drop, nil
}

func (s *GitSnapshots) includes(name string) bool {
	return filepath.IsLocal(name) && name != "." && (s.scope == "." || pathWithin(name, s.scope)) && !pathIn(name, s.excluded)
}

func (s *GitSnapshots) Capture(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitSnapshotBudget)
	defer cancel()
	unlock, err := s.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	if _, err := os.Stat(filepath.Join(s.dir, "HEAD")); errors.Is(err, os.ErrNotExist) {
		if _, err := snapshotGit(ctx, s.dir, "", []string{"init", "--bare", "--quiet", "--template="}); err != nil {
			return "", err
		}
	}
	attributes := filepath.Join(s.dir, "info", "attributes")
	if _, err := os.Stat(attributes); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(attributes), 0700); err != nil {
			return "", err
		}
		// Snapshots preserve worktree bytes even when the project normalizes files.
		if err := os.WriteFile(attributes, []byte("* -text -crlf -eol -filter -ident -working-tree-encoding\n"), 0600); err != nil {
			return "", err
		}
	}
	index := filepath.Join(s.dir, "index")
	_, indexErr := os.Stat(index)
	stage, drop, err := s.capturePaths(ctx, errors.Is(indexErr, os.ErrNotExist))
	if err != nil {
		return "", err
	}
	if len(stage)+len(drop) == 0 && s.lastIndex != nil {
		if current, err := os.Stat(index); err == nil && os.SameFile(current, s.lastIndex) && current.ModTime().Equal(s.lastIndex.ModTime()) {
			return s.lastTree, nil
		}
	}
	if len(drop) != 0 {
		if _, err := snapshotGit(ctx, s.root, s.dir, []string{"update-index", "--force-remove", "-z", "--stdin"}, strings.Join(drop, "\x00")+"\x00"); err != nil {
			return "", err
		}
	}
	if len(stage) != 0 {
		if _, err := snapshotGit(ctx, s.root, s.dir, []string{"update-index", "--add", "--remove", "--replace", "-z", "--stdin"}, strings.Join(stage, "\x00")+"\x00"); err != nil {
			return "", err
		}
	}
	out, err := snapshotGit(ctx, s.root, s.dir, []string{"write-tree"})
	if err != nil {
		return "", err
	}
	s.lastTree = strings.TrimSpace(string(out))
	s.lastIndex, _ = os.Stat(index)
	return s.lastTree, nil
}

const gitUndoVersion = 2

type gitUndo struct {
	Version int    `json:"version"`
	Before  string `json:"before"`
	After   string `json:"after"`
}

func IsGitUndo(manifest string) bool {
	var header struct{ Version int }
	return json.Unmarshal([]byte(manifest), &header) == nil && header.Version == gitUndoVersion
}

func (s *GitSnapshots) Checkpoint(before, after string) (string, error) {
	if before == after || !snapshotTreeID.MatchString(before) || !snapshotTreeID.MatchString(after) {
		return "", nil
	}
	raw, err := json.Marshal(gitUndo{Version: gitUndoVersion, Before: before, After: after})
	return string(raw), err
}

func (s *GitSnapshots) Restore(ctx context.Context, manifests []string) ([]string, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	unlock, err := s.lock(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	plan := make(map[string]string)
	for _, raw := range manifests {
		var change gitUndo
		if err := json.Unmarshal([]byte(raw), &change); err != nil || change.Version != gitUndoVersion ||
			!snapshotTreeID.MatchString(change.Before) || !snapshotTreeID.MatchString(change.After) {
			return nil, nil, errors.New("invalid Git undo checkpoint")
		}
		out, err := snapshotGit(ctx, s.root, s.dir, []string{"diff-tree", "-r", "--no-renames", "--name-status", "-z", change.Before, change.After})
		if err != nil {
			return nil, nil, err
		}
		items := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		for i := 0; i+1 < len(items); i += 2 {
			status, name := items[i], items[i+1]
			if _, exists := plan[name]; exists || !s.includes(name) {
				continue
			}
			if status == "A" {
				plan[name] = ""
			} else {
				plan[name] = change.Before
			}
		}
	}
	groups := make(map[string][]string)
	var restored, removed []string
	for path, tree := range plan {
		if tree == "" {
			removed = append(removed, path)
		} else {
			groups[tree] = append(groups[tree], path)
			restored = append(restored, path)
		}
	}
	view, err := os.OpenRoot(s.root)
	if err != nil {
		return nil, nil, err
	}
	defer view.Close()
	for name := range plan {
		if info, err := view.Lstat(name); err == nil && info.IsDir() {
			return nil, nil, fmt.Errorf("cannot undo %q because it is now a directory", name)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, nil, err
		}
		for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
			info, err := view.Lstat(parent)
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				return nil, nil, fmt.Errorf("cannot undo %q through a symlinked directory", name)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return nil, nil, err
			}
		}
	}
	for _, path := range removed {
		if err := view.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
	}
	for tree, paths := range groups {
		if _, err := snapshotGit(ctx, s.root, s.dir, []string{"restore", "--worktree", "--source=" + tree, "--pathspec-from-file=-", "--pathspec-file-nul"}, strings.Join(paths, "\x00")+"\x00"); err != nil {
			return nil, nil, err
		}
	}
	for _, paths := range [][]string{restored, removed} {
		for i := range paths {
			if s.scope != "." {
				paths[i] = strings.TrimPrefix(paths[i], s.scope+"/")
			}
		}
		sort.Strings(paths)
	}
	return restored, removed, nil
}
