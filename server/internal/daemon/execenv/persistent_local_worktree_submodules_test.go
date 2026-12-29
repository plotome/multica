package execenv

import (
	"path/filepath"
	"testing"
)

func nextPersistentTurn(t *testing.T, params LocalWorktreeParams, taskID string) *LocalWorktree {
	t.Helper()
	params.EnvRoot = t.TempDir()
	params.TaskID = taskID
	wt, err := PrepareLocalWorktree(params, worktreeTestLogger())
	if err != nil {
		t.Fatalf("PrepareLocalWorktree(%s): %v", taskID, err)
	}
	return wt
}

func requireCleanPersistentCheckout(t *testing.T, wt *LocalWorktree) {
	t.Helper()
	if dirty, err := worktreeIsDirty(wt.Path); err != nil || dirty {
		t.Fatalf("persistent checkout is dirty: dirty=%v err=%v", dirty, err)
	}
}

// A run that dies with edits inside a submodule must not block every later turn
// of the conversation, and the edits must reach the branch.
func TestPersistentLocalWorktreeRecoversInterruptedSubmoduleEdits(t *testing.T) {
	t.Parallel()
	repo := newTestRepo(t)
	addLocalTestSubmodule(t, repo, newTestRepo(t), "child", "child")
	params := persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID)

	first := nextPersistentTurn(t, params, turnOneTask)
	writeTestSubmoduleFile(t, filepath.Join(first.Path, "child"), "new.txt", "interrupted\n")

	second := nextPersistentTurn(t, params, turnTwoTask)
	if second.Path != first.Path {
		t.Fatalf("second turn moved to %s, want %s", second.Path, first.Path)
	}
	requireCleanPersistentCheckout(t, second)
	gitlink := gitRun(t, repo, "rev-parse", second.Branch+":child")
	if got := gitRun(t, filepath.Join(repo, "child"), "show", gitlink+":new.txt"); got != "interrupted" {
		t.Fatalf("recovered submodule commit has the wrong contents: %q", got)
	}

	// Cleaning up an idle checkout checkpoints the same way.
	writeTestSubmoduleFile(t, filepath.Join(second.Path, "child"), "late.txt", "late\n")
	removePersistentForTest(t, second)
	gitlink = gitRun(t, repo, "rev-parse", second.Branch+":child")
	if got := gitRun(t, filepath.Join(repo, "child"), "show", gitlink+":late.txt"); got != "late" {
		t.Fatalf("cleanup lost submodule edits: %q", got)
	}
}

// Leftovers go to the hidden ref; the checkout the next turn reuses stands on
// the delivered gitlink again.
func TestPersistentLocalWorktreeReturnsSubmoduleToDeliveredCommit(t *testing.T) {
	t.Parallel()
	repo := newTestRepo(t)
	addLocalTestSubmodule(t, repo, newTestRepo(t), "child", "child")
	params := persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID)

	first := nextPersistentTurn(t, params, turnOneTask)
	writeFile(t, filepath.Join(first.Path, "delivered.txt"), "delivered\n")
	gitRun(t, first.Path, "add", "delivered.txt")
	gitRun(t, first.Path, "commit", "-m", "deliver intended file")
	writeTestSubmoduleFile(t, filepath.Join(first.Path, "child"), "scratch.txt", "leftover\n")
	outcome, err := first.Finalize(worktreeTestLogger())
	if err != nil || outcome.LeftoverRef == "" {
		t.Fatalf("Finalize = %+v, %v", outcome, err)
	}
	requireCleanPersistentCheckout(t, first)
	leftover := gitRun(t, repo, "rev-parse", outcome.LeftoverRef+":child")
	if got := gitRun(t, filepath.Join(repo, "child"), "show", leftover+":scratch.txt"); got != "leftover" {
		t.Fatalf("submodule leftovers are unavailable: %q", got)
	}

	second := nextPersistentTurn(t, params, turnTwoTask)
	requireCleanPersistentCheckout(t, second)
	if _, err := second.Finalize(worktreeTestLogger()); err != nil {
		t.Fatal(err)
	}
	removePersistentForTest(t, second)
}

// Once the branch is merged, the next turn restarts from HEAD. A squash merge
// leaves the submodule on a commit HEAD's gitlink does not descend from.
func TestPersistentLocalWorktreeResetsSubmoduleAfterMerge(t *testing.T) {
	t.Parallel()
	repo := newTestRepo(t)
	addLocalTestSubmodule(t, repo, newTestRepo(t), "child", "child")
	params := persistentParamsForTest(t, repo, t.TempDir(), testBranchOwner.AgentID)

	first := nextPersistentTurn(t, params, turnOneTask)
	writeTestSubmoduleFile(t, filepath.Join(first.Path, "child"), "new.txt", "delivered\n")
	if _, err := first.Finalize(worktreeTestLogger()); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(repo, "child")
	writeTestSubmoduleFile(t, child, "squashed.txt", "squashed\n")
	gitRun(t, child, "add", "squashed.txt")
	gitRun(t, child, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "squashed child change")
	squashed := gitRun(t, child, "rev-parse", "HEAD")
	gitRun(t, repo, "merge", "--no-ff", "-s", "ours", "-m", "merge the conversation branch", first.Branch)
	gitRun(t, repo, "add", "child")
	gitRun(t, repo, "commit", "-m", "use the squashed child change")

	second := nextPersistentTurn(t, params, turnTwoTask)
	if got := gitRun(t, filepath.Join(second.Path, "child"), "rev-parse", "HEAD"); got != squashed {
		t.Fatalf("submodule stands on %s, want %s", got, squashed)
	}
	requireCleanPersistentCheckout(t, second)
	if _, err := second.Finalize(worktreeTestLogger()); err != nil {
		t.Fatal(err)
	}
	removePersistentForTest(t, second)
}
