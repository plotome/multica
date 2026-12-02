package execenv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Persistent local worktrees are materialized by cloning a daemon-owned base
// checkout instead of having git write every tracked file again. On a
// copy-on-write volume (APFS) a clone shares data blocks with its base, so a
// new checkout of a large repository costs only the files that differ from the
// base, not the whole tree.
//
// The base is NOT a registered git worktree. It is a bare file tree plus a
// private index, kept at the user's HEAD with `read-tree -u` against the
// repository's common git dir. That keeps it out of `git worktree list`, out of
// the user's refs and hooks, and out of reach of `git worktree prune`. It is
// only read or written while the repository lock (lockGitRoot) is held.
//
// A new worktree is registered with `git worktree add --no-checkout`, then the
// base tree is cloned into place, the base index is copied in and refreshed,
// and a forced `git checkout` moves it to the branch's commit. That last step
// writes only the files that differ from the base and runs post-checkout hooks
// exactly like a normal `worktree add` does.
//
// Cloning is skipped — and the worktree is checked out normally — when the
// platform has no clone primitive, when the tree uses filter attributes, or
// when preparing the base fails. Every such checkout records why in the
// persistent worktree record (WorktreeMaterialization), so the daemon GC can
// report how many checkouts fell back.

const (
	localWorktreeCloneBaseDir       = ".local-worktree-clone-base"
	localWorktreeCloneBaseMarker    = "base.json"
	localWorktreeCloneBaseTreeDir   = "tree"
	localWorktreeCloneBaseIndexFile = "index"

	// MaterializationClone / MaterializationCheckout are the values recorded in
	// PersistentLocalWorktreeRecord.Materialization.
	MaterializationClone    = "clone"
	MaterializationCheckout = "checkout"

	cloneFallbackUnsupported = "unsupported_platform"
	cloneFallbackFilter      = "filter_attribute"
	cloneFallbackBase        = "base_unavailable"
	cloneFallbackClone       = "clone_failed"
	cloneFallbackIndex       = "index_seed_failed"
)

// cloneTree is replaceable so tests can exercise a failing clone on a volume
// that supports it.
var cloneTree = cloneTreeNative

// worktreeMaterialization is how one checkout got its files.
type worktreeMaterialization struct {
	Mode           string
	FallbackReason string
}

// cloneBase is a prepared base checkout at a specific commit.
type cloneBase struct {
	tree   string
	index  string
	commit string
}

type cloneBaseMarker struct {
	Commit  string `json:"commit"`
	Tree    string `json:"tree"`
	Filters bool   `json:"filters"`
}

// baseGitConfig disables index features that would make the private index
// depend on files outside it (split index, untracked cache, fsmonitor), so a
// plain copy of the index file is a complete index for the new worktree.
var baseGitConfig = []string{
	"-c", "core.splitIndex=false",
	"-c", "core.untrackedCache=false",
	"-c", "core.fsmonitor=false",
}

func cloneBaseRoot(workspacesRoot, gitRoot string) string {
	sum := sha256.Sum256([]byte(gitRoot))
	return filepath.Join(workspacesRoot, localWorktreeCloneBaseDir, hex.EncodeToString(sum[:16]))
}

// prepareCloneBase brings the base checkout for gitRoot to commit and returns
// it, or returns the reason this checkout has to be materialized normally.
// Caller holds the repository lock.
func prepareCloneBase(workspacesRoot, gitRoot, commit string, logger *slog.Logger) (*cloneBase, string) {
	if !cloneTreeSupported {
		return nil, cloneFallbackUnsupported
	}
	base, filters, err := refreshCloneBase(cloneBaseRoot(workspacesRoot, gitRoot), gitRoot, commit, logger)
	if err != nil {
		if logger != nil {
			logger.Warn("execenv: clone base unavailable; checking out the worktree normally",
				"git_root", gitRoot, "error", err)
		}
		return nil, cloneFallbackBase
	}
	if filters {
		return nil, cloneFallbackFilter
	}
	return base, ""
}

func refreshCloneBase(root, gitRoot, commit string, logger *slog.Logger) (*cloneBase, bool, error) {
	commonDir, err := gitCommonDirFor(gitRoot)
	if err != nil {
		return nil, false, err
	}
	base := &cloneBase{
		tree:   filepath.Join(root, localWorktreeCloneBaseTreeDir),
		index:  filepath.Join(root, localWorktreeCloneBaseIndexFile),
		commit: commit,
	}
	git := func(args ...string) (string, error) {
		env := []string{"GIT_DIR=" + commonDir, "GIT_WORK_TREE=" + base.tree, "GIT_INDEX_FILE=" + base.index}
		return runGitTrimmedEnv(base.tree, env, append(append([]string{}, baseGitConfig...), args...)...)
	}

	marker, markerErr := readCloneBaseMarker(root)
	if markerErr == nil {
		if reason := cloneBaseDirtyReason(base, marker, git); reason != "" {
			if logger != nil {
				logger.Warn("execenv: clone base does not match its record; rebuilding it",
					"git_root", gitRoot, "base", root, "reason", reason)
			}
			markerErr = errors.New(reason)
		}
	}
	if markerErr != nil {
		if err := os.RemoveAll(root); err != nil {
			return nil, false, fmt.Errorf("remove clone base: %w", err)
		}
		if err := os.MkdirAll(base.tree, 0o700); err != nil {
			return nil, false, fmt.Errorf("create clone base: %w", err)
		}
		marker = cloneBaseMarker{}
	}
	if marker.Commit == commit {
		return base, marker.Filters, nil
	}

	// With the index describing the tree on disk, a one-tree reset rewrites
	// only the files whose content differs between the two commits and
	// removes files (and the directories they leave empty) that are gone.
	if _, err := git("read-tree", "--reset", "-u", commit); err != nil {
		_ = os.Remove(filepath.Join(root, localWorktreeCloneBaseMarker))
		return nil, false, fmt.Errorf("update clone base to %s: %w", commit, err)
	}
	tree, err := git("write-tree")
	if err != nil {
		return nil, false, err
	}
	want, err := runGitTrimmed(gitRoot, "rev-parse", "--verify", commit+"^{tree}")
	if err != nil {
		return nil, false, err
	}
	if tree != want {
		return nil, false, fmt.Errorf("clone base index has tree %s after update, want %s", tree, want)
	}
	if others, err := git("ls-files", "--others", "--directory"); err != nil {
		return nil, false, err
	} else if others != "" {
		return nil, false, fmt.Errorf("clone base has untracked entries after update: %s", firstLine(others))
	}
	filters, err := treeUsesFilters(commonDir, base)
	if err != nil {
		return nil, false, err
	}
	marker = cloneBaseMarker{Commit: commit, Tree: tree, Filters: filters}
	if err := writeCloneBaseMarker(root, marker); err != nil {
		return nil, false, err
	}
	return base, filters, nil
}

// cloneBaseDirtyReason proves the base on disk is exactly the tree its marker
// names: every tracked file unchanged, nothing untracked or ignored, and the
// index at the recorded tree. Anything else could leak into a clone.
func cloneBaseDirtyReason(base *cloneBase, marker cloneBaseMarker, git func(...string) (string, error)) string {
	if info, err := os.Lstat(base.tree); err != nil || !info.IsDir() {
		return "tree directory missing"
	}
	if _, err := os.Stat(base.index); err != nil {
		return "index missing"
	}
	if _, err := git("update-index", "-q", "--refresh"); err != nil {
		return "index refresh failed: " + err.Error()
	}
	if _, err := git("diff-files", "--quiet"); err != nil {
		return "tracked files modified"
	}
	if others, err := git("ls-files", "--others", "--directory"); err != nil {
		return "list untracked failed: " + err.Error()
	} else if others != "" {
		return "untracked entry " + firstLine(others)
	}
	if tree, err := git("write-tree"); err != nil || tree != marker.Tree {
		return "index tree differs from record"
	}
	return ""
}

// treeUsesFilters reports whether any tracked path has a filter attribute. A
// filter's smudge step may depend on state outside the tree, so such
// checkouts always go through git.
func treeUsesFilters(commonDir string, base *cloneBase) (bool, error) {
	env := []string{"GIT_DIR=" + commonDir, "GIT_WORK_TREE=" + base.tree, "GIT_INDEX_FILE=" + base.index}
	files, err := runGitStdin(base.tree, env, "", append(append([]string{}, baseGitConfig...), "ls-files", "-z")...)
	if err != nil {
		return false, err
	}
	if files == "" {
		return false, nil
	}
	attrs, err := runGitStdin(base.tree, env, files, append(append([]string{}, baseGitConfig...), "check-attr", "-z", "--cached", "--stdin", "filter")...)
	if err != nil {
		return false, err
	}
	// -z output is <path> NUL <attribute> NUL <value> NUL, repeated.
	fields := strings.Split(strings.TrimSuffix(attrs, "\x00"), "\x00")
	for i := 2; i < len(fields); i += 3 {
		if fields[i] != "unspecified" && fields[i] != "unset" {
			return true, nil
		}
	}
	return false, nil
}

// runGitStdin runs git with stdin and returns stdout untrimmed.
func runGitStdin(dir string, extraEnv []string, stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return string(out), withGitStderr(err)
	}
	return string(out), nil
}

func readCloneBaseMarker(root string) (cloneBaseMarker, error) {
	var marker cloneBaseMarker
	data, err := os.ReadFile(filepath.Join(root, localWorktreeCloneBaseMarker))
	if err != nil {
		return marker, err
	}
	if err := json.Unmarshal(data, &marker); err != nil {
		return marker, err
	}
	if marker.Commit == "" || marker.Tree == "" {
		return marker, errors.New("clone base marker is incomplete")
	}
	return marker, nil
}

func writeCloneBaseMarker(root string, marker cloneBaseMarker) error {
	data, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	tmp := filepath.Join(root, "."+localWorktreeCloneBaseMarker+"."+strconv.Itoa(os.Getpid()))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(root, localWorktreeCloneBaseMarker))
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// materializeFromClone fills a worktree created with `--no-checkout` (whose
// directory holds only its .git file) from base, then checks out HEAD so the
// tree, index and hooks end up exactly as a normal `worktree add` leaves them.
//
// A failure before the base tree is in place falls back to checking out every
// file; a failure after it leaves files that only a checkout can reconcile, so
// the same forced checkout runs without the seeded index. Only a failure of
// that checkout itself (or of the directory swap) is returned as an error.
func materializeFromClone(worktreePath string, base *cloneBase, logger *slog.Logger) (worktreeMaterialization, error) {
	result := worktreeMaterialization{Mode: MaterializationClone}
	fallback := func(reason string, err error) {
		result = worktreeMaterialization{Mode: MaterializationCheckout, FallbackReason: reason}
		if logger != nil {
			logger.Warn("execenv: could not clone the worktree from its base; checking it out normally",
				"path", worktreePath, "reason", reason, "error", err)
		}
	}

	if err := swapInClone(worktreePath, base.tree); err != nil {
		var swapErr *cloneSwapError
		if errors.As(err, &swapErr) {
			return result, err
		}
		fallback(cloneFallbackClone, err)
	} else if err := seedIndex(worktreePath, base.index); err != nil {
		fallback(cloneFallbackIndex, err)
		if indexPath, pathErr := worktreeIndexPath(worktreePath); pathErr == nil {
			_ = os.Remove(indexPath)
		}
	}
	if out, err := runGit(worktreePath, "checkout", "-f", "-q"); err != nil {
		return result, fmt.Errorf("execenv: check out the new worktree: %s: %w", strings.TrimSpace(out), err)
	}
	return result, nil
}

// cloneSwapError marks a failure that left the worktree directory itself in
// an unknown state; the caller must remove the worktree.
type cloneSwapError struct{ err error }

func (e *cloneSwapError) Error() string {
	return "execenv: replace worktree directory with clone: " + e.err.Error()
}
func (e *cloneSwapError) Unwrap() error { return e.err }

// swapInClone clones baseTree next to worktreePath, moves the worktree's .git
// file into the clone and renames the clone into place. Every step before the
// final rename is undone on failure, leaving the worktree as it was.
func swapInClone(worktreePath, baseTree string) error {
	tmp := fmt.Sprintf("%s.clone-%d-%d", worktreePath, os.Getpid(), time.Now().UnixNano())
	if err := cloneTree(baseTree, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	gitFile := filepath.Join(worktreePath, ".git")
	if err := os.Rename(gitFile, filepath.Join(tmp, ".git")); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.Remove(worktreePath); err != nil {
		if restoreErr := os.Rename(filepath.Join(tmp, ".git"), gitFile); restoreErr != nil {
			return &cloneSwapError{errors.Join(err, restoreErr)}
		}
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.Rename(tmp, worktreePath); err != nil {
		return &cloneSwapError{err}
	}
	return nil
}

func worktreeIndexPath(worktreePath string) (string, error) {
	path, err := runGitTrimmed(worktreePath, "rev-parse", "--git-path", "index")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(worktreePath, path)
	}
	return path, nil
}

// seedIndex installs a copy of the base index and refreshes its stat data:
// cloned files have new inodes and change times, and without the refresh the
// following checkout would consider every file stale and rewrite it.
func seedIndex(worktreePath, baseIndex string) error {
	indexPath, err := worktreeIndexPath(worktreePath)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(baseIndex)
	if err != nil {
		return err
	}
	tmp := indexPath + ".multica-seed"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, indexPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if out, err := runGitEnv(worktreePath, nil, append(append([]string{}, baseGitConfig...), "update-index", "-q", "--refresh")...); err != nil {
		return fmt.Errorf("refresh seeded index: %s: %w", strings.TrimSpace(out), err)
	}
	return nil
}
