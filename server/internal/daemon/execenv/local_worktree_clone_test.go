package execenv

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// cloneTestRepo builds a repository whose tree exercises what a clone has to
// preserve: an executable, a symlink, nested directories, and a post-checkout
// hook that records every run outside the tree.
func cloneTestRepo(t *testing.T) (repo, hookLog string) {
	t.Helper()
	repo = newTestRepo(t)
	writeFile(t, filepath.Join(repo, "bin", "run.sh"), "#!/bin/sh\necho run\n")
	if err := os.Chmod(filepath.Join(repo, "bin", "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "deep", "a", "b", "c.txt"), "nested\n")
	if err := os.Symlink("deep/a/b/c.txt", filepath.Join(repo, "link.txt")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "tree with modes and links")

	hooks := t.TempDir()
	hookLog = filepath.Join(t.TempDir(), "post-checkout.log")
	writeFile(t, filepath.Join(hooks, "post-checkout"), fmt.Sprintf("#!/bin/sh\necho \"$3 $(pwd -P)\" >> %q\n", hookLog))
	if err := os.Chmod(filepath.Join(hooks, "post-checkout"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "config", "core.hooksPath", hooks)
	return repo, hookLog
}

// treeSnapshot describes every entry under root except .git: file content,
// permission bits and symlink targets.
func treeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if rel == ".git" {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			out[rel] = "link:" + target
		case info.IsDir():
			out[rel] = "dir"
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[rel] = fmt.Sprintf("%v:%s", info.Mode().Perm()&0o111 != 0, data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func requireSameTree(t *testing.T, got, want map[string]string) {
	t.Helper()
	var diffs []string
	for k, v := range want {
		if got[k] != v {
			diffs = append(diffs, fmt.Sprintf("%s: got %q want %q", k, got[k], v))
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("%s: unexpected", k))
		}
	}
	sort.Strings(diffs)
	if len(diffs) > 0 {
		t.Fatalf("tree differs from a plain checkout:\n%s", strings.Join(diffs, "\n"))
	}
}

// plainCheckoutSnapshot checks commit out with an ordinary `worktree add` and
// returns its tree, the reference a cloned checkout must match.
func plainCheckoutSnapshot(t *testing.T, repo, commit string) map[string]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plain")
	gitRun(t, repo, "-c", "core.hooksPath=/dev/null", "worktree", "add", "-q", "--detach", path, commit)
	defer gitRun(t, repo, "worktree", "remove", "--force", path)
	return treeSnapshot(t, path)
}

func wantMaterialization(t *testing.T, wt *LocalWorktree, mode, reason string) {
	t.Helper()
	record, err := readPersistentLocalWorktreeRecord(wt.PersistentEntryRoot)
	if err != nil {
		t.Fatal(err)
	}
	if record.Materialization != mode || record.MaterializationFallback != reason {
		t.Fatalf("materialization = %q/%q, want %q/%q", record.Materialization, record.MaterializationFallback, mode, reason)
	}
}

func requireClean(t *testing.T, dir string) {
	t.Helper()
	if out := gitRun(t, dir, "status", "--porcelain", "--untracked-files=all"); out != "" {
		t.Fatalf("worktree not clean after prepare:\n%s", out)
	}
}

func requireCloneSupport(t *testing.T) {
	t.Helper()
	if !cloneTreeSupported {
		t.Skip("directory clones are only implemented on darwin")
	}
	probe := t.TempDir()
	if err := os.Mkdir(filepath.Join(probe, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := cloneTreeNative(filepath.Join(probe, "src"), filepath.Join(probe, "dst")); err != nil {
		t.Skipf("temp volume does not support clones: %v", err)
	}
}

func TestPersistentWorktreeClonedFromBaseMatchesPlainCheckout(t *testing.T) {
	requireCloneSupport(t)
	repo, hookLog := cloneTestRepo(t)
	root := t.TempDir()
	params := persistentParamsForTest(t, repo, root, testBranchOwner.AgentID)

	wt, err := PrepareLocalWorktree(params, worktreeTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer removePersistentForTest(t, wt)
	wantMaterialization(t, wt, MaterializationClone, "")
	requireClean(t, wt.Path)
	requireSameTree(t, treeSnapshot(t, wt.Path), plainCheckoutSnapshot(t, repo, "HEAD"))

	// The hook ran once, as a branch checkout, inside the new worktree.
	log := strings.TrimSpace(readFile(t, hookLog))
	resolved, _ := filepath.EvalSymlinks(wt.Path)
	if log != "1 "+resolved {
		t.Fatalf("post-checkout runs = %q, want one branch checkout in %s", log, resolved)
	}
	// Files equal between the base and the target are cloned, not rewritten:
	// back-date the base and prepare another conversation from it.
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	baseTree := filepath.Join(cloneBaseRoot(root, repo), localWorktreeCloneBaseTreeDir)
	if err := os.Chtimes(filepath.Join(baseTree, "keep.txt"), old, old); err != nil {
		t.Fatal(err)
	}
	other, err := PrepareLocalWorktree(persistentParamsForTest(t, repo, root, "11112222-3333-4444-5555-0000000000bb"), worktreeTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer removePersistentForTest(t, other)
	requireClean(t, other.Path)
	if info, err := os.Stat(filepath.Join(other.Path, "keep.txt")); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("keep.txt was rewritten instead of cloned: %v, %v", info.ModTime(), err)
	}

	// The base is not a registered worktree of the user's repository.
	if out := gitRun(t, repo, "worktree", "list", "--porcelain"); strings.Contains(out, localWorktreeCloneBaseDir) {
		t.Fatalf("clone base registered as a worktree:\n%s", out)
	}
}

func TestPersistentWorktreeCloneBaseFollowsHeadAndRebuildsWhenDirty(t *testing.T) {
	requireCloneSupport(t)
	repo, _ := cloneTestRepo(t)
	root := t.TempDir()
	baseRoot := cloneBaseRoot(root, repo)

	first, err := PrepareLocalWorktree(persistentParamsForTest(t, repo, root, testBranchOwner.AgentID), worktreeTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer removePersistentForTest(t, first)

	// HEAD moves: a file changes, one is deleted along with its directory, one
	// is added. The base must follow without leaving the old entries behind.
	writeFile(t, filepath.Join(repo, "tracked.txt"), "moved on\n")
	gitRun(t, repo, "rm", "-q", "-r", "deep")
	writeFile(t, filepath.Join(repo, "added.txt"), "new\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "advance")
	head := gitRun(t, repo, "rev-parse", "HEAD")

	// Contaminate the base: an untracked file, an ignored-looking directory and
	// an edit to a tracked file. None of it may reach a clone.
	writeFile(t, filepath.Join(baseRoot, localWorktreeCloneBaseTreeDir, "stray.txt"), "stray\n")
	writeFile(t, filepath.Join(baseRoot, localWorktreeCloneBaseTreeDir, "node_modules", "x"), "x\n")
	writeFile(t, filepath.Join(baseRoot, localWorktreeCloneBaseTreeDir, "keep.txt"), "tampered\n")

	otherAgent := "11112222-3333-4444-5555-0000000000aa"
	second, err := PrepareLocalWorktree(persistentParamsForTest(t, repo, root, otherAgent), worktreeTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer removePersistentForTest(t, second)
	wantMaterialization(t, second, MaterializationClone, "")
	requireClean(t, second.Path)
	requireSameTree(t, treeSnapshot(t, second.Path), plainCheckoutSnapshot(t, repo, head))

	marker, err := readCloneBaseMarker(baseRoot)
	if err != nil || marker.Commit != head {
		t.Fatalf("base marker = %+v, %v; want commit %s", marker, err, head)
	}
	requireSameTree(t, treeSnapshot(t, filepath.Join(baseRoot, localWorktreeCloneBaseTreeDir)), plainCheckoutSnapshot(t, repo, head))
}

func TestPersistentWorktreeFallsBackWhenCloneFails(t *testing.T) {
	requireCloneSupport(t)
	repo, hookLog := cloneTestRepo(t)
	orig := cloneTree
	cloneTree = func(src, dst string) error { return errors.New("simulated: operation not supported") }
	defer func() { cloneTree = orig }()

	wt, err := PrepareLocalWorktree(persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID), worktreeTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer removePersistentForTest(t, wt)
	wantMaterialization(t, wt, MaterializationCheckout, cloneFallbackClone)
	requireClean(t, wt.Path)
	requireSameTree(t, treeSnapshot(t, wt.Path), plainCheckoutSnapshot(t, repo, "HEAD"))
	if log := strings.TrimSpace(readFile(t, hookLog)); strings.Count(log, "\n") != 0 || !strings.HasPrefix(log, "1 ") {
		t.Fatalf("post-checkout runs = %q, want exactly one", log)
	}
	if leftovers, _ := filepath.Glob(wt.Path + ".clone-*"); len(leftovers) != 0 {
		t.Fatalf("failed clone left %v behind", leftovers)
	}
}

func TestPersistentWorktreeSkipsCloneForFilterAttributes(t *testing.T) {
	requireCloneSupport(t)
	repo, _ := cloneTestRepo(t)
	gitRun(t, repo, "config", "filter.passthrough.clean", "cat")
	gitRun(t, repo, "config", "filter.passthrough.smudge", "cat")
	writeFile(t, filepath.Join(repo, ".gitattributes"), "*.txt filter=passthrough\n")
	gitRun(t, repo, "add", ".gitattributes")
	gitRun(t, repo, "commit", "-q", "-m", "filters")

	wt, err := PrepareLocalWorktree(persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID), worktreeTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer removePersistentForTest(t, wt)
	wantMaterialization(t, wt, MaterializationCheckout, cloneFallbackFilter)
	requireClean(t, wt.Path)
}

func TestPersistentWorktreeUnsupportedPlatformRecordsFallback(t *testing.T) {
	if cloneTreeSupported {
		t.Skip("platform supports clones")
	}
	repo := newTestRepo(t)
	wt, err := PrepareLocalWorktree(persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID), worktreeTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer removePersistentForTest(t, wt)
	wantMaterialization(t, wt, MaterializationCheckout, cloneFallbackUnsupported)
}

// After GC removes the physical checkout, the next turn re-materializes it
// from the base: a continued branch must still carry its earlier work, and a
// branch merged into HEAD must restart at HEAD.
func TestPersistentWorktreeClonedAgainContinuesOrResetsBranch(t *testing.T) {
	requireCloneSupport(t)
	for _, merged := range []bool{false, true} {
		t.Run(map[bool]string{false: "continue", true: "merged-reset"}[merged], func(t *testing.T) {
			repo, _ := cloneTestRepo(t)
			root := t.TempDir()
			params := persistentParamsForTest(t, repo, root, testBranchOwner.AgentID)
			first, err := PrepareLocalWorktree(params, worktreeTestLogger())
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(first.Path, "agent.txt"), "turn one\n")
			if _, err := first.Finalize(worktreeTestLogger()); err != nil {
				t.Fatal(err)
			}
			tip := gitRun(t, repo, "rev-parse", first.Branch)
			removePersistentForTest(t, first)
			if merged {
				gitRun(t, repo, "merge", "-q", "--ff-only", first.Branch)
				writeFile(t, filepath.Join(repo, "tracked.txt"), "after merge\n")
				gitRun(t, repo, "commit", "-q", "-am", "after merge")
			}

			params.EnvRoot = t.TempDir()
			params.TaskID = "11112222-3333-4444-5555-999900002222"
			next, err := PrepareLocalWorktree(params, worktreeTestLogger())
			if err != nil {
				t.Fatal(err)
			}
			defer removePersistentForTest(t, next)
			if next.Branch != first.Branch {
				t.Fatalf("branch = %s, want %s", next.Branch, first.Branch)
			}
			wantMaterialization(t, next, MaterializationClone, "")
			requireClean(t, next.Path)
			wantCommit := tip
			if merged {
				wantCommit = gitRun(t, repo, "rev-parse", "HEAD")
				if next.Continued {
					t.Fatal("merged branch was continued instead of reset")
				}
			} else if !next.Continued {
				t.Fatal("branch was not continued")
			}
			requireSameTree(t, treeSnapshot(t, next.Path), plainCheckoutSnapshot(t, repo, wantCommit))
			if got := readFile(t, filepath.Join(next.Path, "agent.txt")); got != "turn one\n" {
				t.Fatalf("agent.txt = %q", got)
			}
		})
	}
}

func TestPersistentWorktreeConcurrentClones(t *testing.T) {
	requireCloneSupport(t)
	repo, _ := cloneTestRepo(t)
	root := t.TempDir()
	want := plainCheckoutSnapshot(t, repo, "HEAD")

	const n = 6
	results := make([]*LocalWorktree, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		params := persistentParamsForTest(t, repo, root, fmt.Sprintf("11112222-3333-4444-5555-%012d", 100+i))
		params.TaskID = fmt.Sprintf("11112222-3333-4444-5555-%012d", 200+i)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = PrepareLocalWorktree(params, worktreeTestLogger())
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("prepare %d: %v", i, errs[i])
		}
		defer removePersistentForTest(t, results[i])
		wantMaterialization(t, results[i], MaterializationClone, "")
		requireClean(t, results[i].Path)
		requireSameTree(t, treeSnapshot(t, results[i].Path), want)
	}
	if runtime.GOOS == "darwin" {
		if leftovers, _ := filepath.Glob(filepath.Join(root, ".persistent-local-worktrees", "*", "*.clone-*")); len(leftovers) != 0 {
			t.Fatalf("clone temp dirs left behind: %v", leftovers)
		}
	}
}
