package execenv

import (
	"os"
	"path/filepath"
	"testing"
)

// newNestedRepo creates a repository inside the checkout with one commit of its
// own that exists nowhere else.
func newNestedRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "init")
	writeFile(t, filepath.Join(dir, "nested.txt"), "nested work\n")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "nested commit")
	return gitRun(t, dir, "rev-parse", "HEAD")
}

func commitInTurn(t *testing.T, wt *LocalWorktree, name string) {
	t.Helper()
	writeFile(t, filepath.Join(wt.Path, name), "delivered\n")
	gitRun(t, wt.Path, "add", name)
	gitRun(t, wt.Path, "commit", "-m", "add "+name)
}

// requireSetAside finds the one saved copy of the nested repository at rel and
// checks its commit is still readable there.
func requireSetAside(t *testing.T, wt *LocalWorktree, rel, commit string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(NestedRepositoriesDir(wt.PersistentEntryRoot), "*", rel))
	if err != nil || len(matches) != 1 {
		t.Fatalf("saved copies of %s = %v, %v", rel, matches, err)
	}
	if got := gitRun(t, matches[0], "cat-file", "-t", commit); got != "commit" {
		t.Fatalf("saved %s lost commit %s: %q", rel, commit, got)
	}
	return matches[0]
}

func TestPersistentLocalWorktreeSetsAsideNestedRepository(t *testing.T) {
	t.Parallel()
	repo := newTestRepo(t)
	params := persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID)

	first := nextPersistentTurn(t, params, turnOneTask)
	commit := newNestedRepo(t, filepath.Join(first.Path, "vendor", "clone"))
	empty := filepath.Join(first.Path, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, empty, "init")
	commitInTurn(t, first, "delivered.txt")
	finalizeOK(t, first)
	requireCleanPersistentCheckout(t, first)
	requireSetAside(t, first, "vendor/clone", commit)

	second := nextPersistentTurn(t, params, turnTwoTask)
	requireCleanPersistentCheckout(t, second)
	if want := NestedRepositoriesDir(second.PersistentEntryRoot); second.SetAsideRepositories != want {
		t.Fatalf("SetAsideRepositories = %q, want %q", second.SetAsideRepositories, want)
	}
	finalizeOK(t, second)
	removePersistentForTest(t, second)
	requireSetAside(t, second, "vendor/clone", commit)
}

func TestPersistentLocalWorktreeSetsAsideUncommittedSubmoduleAdd(t *testing.T) {
	t.Parallel()
	repo := newTestRepo(t)
	source := newTestRepo(t)
	params := persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID)

	first := nextPersistentTurn(t, params, turnOneTask)
	commitInTurn(t, first, "delivered.txt")
	gitRun(t, first.Path, "-c", "protocol.file.allow=always", "submodule", "add", "--name", "child", "--", source, "child")
	child := filepath.Join(first.Path, "child")
	writeTestSubmoduleFile(t, child, "new.txt", "child work\n")
	gitRun(t, child, "add", "new.txt")
	gitRun(t, child, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "child commit")
	commit := gitRun(t, child, "rev-parse", "HEAD")
	finalizeOK(t, first)
	requireCleanPersistentCheckout(t, first)

	second := nextPersistentTurn(t, params, turnTwoTask)
	requireCleanPersistentCheckout(t, second)
	// The saved copy stays usable without the checkout it was cloned in.
	removePersistentForTest(t, second)
	requireSetAside(t, second, "child", commit)
}

// The agent staged the clone's gitlink itself and left edits inside it.
func TestPersistentLocalWorktreeSetsAsideCommittedGitlink(t *testing.T) {
	t.Parallel()
	repo := newTestRepo(t)
	params := persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID)

	first := nextPersistentTurn(t, params, turnOneTask)
	clone := filepath.Join(first.Path, "clone")
	commit := newNestedRepo(t, clone)
	gitRun(t, first.Path, "add", "clone")
	gitRun(t, first.Path, "commit", "-m", "add gitlink")
	writeFile(t, filepath.Join(clone, "dirty.txt"), "uncommitted\n")
	finalizeOK(t, first)
	requireCleanPersistentCheckout(t, first)
	saved := requireSetAside(t, first, "clone", commit)
	if got := readFile(t, filepath.Join(saved, "dirty.txt")); got != "uncommitted\n" {
		t.Fatalf("saved edit = %q", got)
	}

	second := nextPersistentTurn(t, params, turnTwoTask)
	requireCleanPersistentCheckout(t, second)
}

// A checkout an earlier daemon left stuck in leftover cleanup starts again.
func TestPersistentLocalWorktreeRecoversCleanupStuckOnNestedRepository(t *testing.T) {
	t.Parallel()
	repo := newTestRepo(t)
	params := persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID)

	first := nextPersistentTurn(t, params, turnOneTask)
	commit := newNestedRepo(t, filepath.Join(first.Path, "clone"))
	if err := first.markPendingLeftoverCleanup(); err != nil {
		t.Fatal(err)
	}

	second := nextPersistentTurn(t, params, turnTwoTask)
	requireCleanPersistentCheckout(t, second)
	requireSetAside(t, second, "clone", commit)
}

// A linked worktree the agent added inside the checkout stays registered.
func TestPersistentLocalWorktreeSetsAsideLinkedWorktree(t *testing.T) {
	t.Parallel()
	repo := newTestRepo(t)
	params := persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID)

	first := nextPersistentTurn(t, params, turnOneTask)
	linked := filepath.Join(first.Path, "linked")
	gitRun(t, first.Path, "worktree", "add", "--detach", linked)
	commit := gitRun(t, linked, "rev-parse", "HEAD")
	commitInTurn(t, first, "delivered.txt")
	finalizeOK(t, first)
	saved := requireSetAside(t, first, "linked", commit)
	gitRun(t, repo, "worktree", "prune")
	if got := gitRun(t, saved, "status", "--porcelain"); got != "" {
		t.Fatalf("saved worktree status = %q", got)
	}
}
