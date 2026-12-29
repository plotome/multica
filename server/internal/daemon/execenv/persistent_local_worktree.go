package execenv

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	persistentLocalWorktreesDir         = ".persistent-local-worktrees"
	persistentLocalWorktreeStateFile    = "state.json"
	persistentLocalWorktreeStateVersion = 1
)

// PersistentLocalWorktreeRecord is the daemon-owned lifecycle record for one
// physical local_directory worktree. Its branch and worktree registration live
// in the user's repository; this record gives GC enough provenance to
// unregister the daemon-owned checkout without trusting paths discovered from
// the filesystem.
type PersistentLocalWorktreeRecord struct {
	Version          int    `json:"version"`
	WorkspaceID      string `json:"workspace_id"`
	AgentID          string `json:"agent_id"`
	ConversationID   string `json:"conversation_id"`
	ConversationKind string `json:"conversation_kind"`
	GitRoot          string `json:"git_root"`
	WorktreePath     string `json:"worktree_path"`
	WorkDir          string `json:"work_dir"`
	Branch           string `json:"branch"`
	Provider         string `json:"provider"`
	// PendingLeftoverCleanup prevents crash recovery from committing changes
	// that a prior turn chose to keep off the branch.
	PendingLeftoverCleanup bool `json:"pending_leftover_cleanup,omitempty"`
	// Materialization is how the checkout got its files: MaterializationClone
	// or MaterializationCheckout. MaterializationFallback names why a checkout
	// that should have been cloned was not. Empty on records written before
	// cloning existed.
	Materialization         string    `json:"materialization,omitempty"`
	MaterializationFallback string    `json:"materialization_fallback,omitempty"`
	LastUsedAt              time.Time `json:"last_used_at"`

	EntryRoot string `json:"-"`
}

// PersistentLocalWorktreesRoot returns the daemon-owned registry directory.
// It is deliberately outside task env roots: task logs, credentials and
// provider overlays keep their per-run lifecycle while only the checkout cwd
// survives between turns.
func PersistentLocalWorktreesRoot(workspacesRoot string) string {
	if strings.TrimSpace(workspacesRoot) == "" {
		return ""
	}
	return filepath.Join(workspacesRoot, persistentLocalWorktreesDir)
}

// PersistentLocalWorktreeEntryPath derives the stable lock / storage key for a
// (repository, agent, conversation) tuple. Names and issue identifiers are not
// part of identity because both can change; the canonical repository root and
// server UUIDs cannot.
func PersistentLocalWorktreeEntryPath(workspacesRoot, localPath, workspaceID, agentID, conversationKind, conversationID string) (string, error) {
	if strings.TrimSpace(workspacesRoot) == "" || workspaceID == "" || agentID == "" || conversationID == "" {
		return "", errors.New("execenv: persistent local worktree requires workspaces root, workspace, agent, and conversation ids")
	}
	if conversationKind != string(GCKindIssue) && conversationKind != string(GCKindChat) && conversationKind != string(GCKindDoc) {
		return "", fmt.Errorf("execenv: unsupported persistent local worktree conversation kind %q", conversationKind)
	}
	gitRoot, err := resolveGitRoot(localPath)
	if err != nil {
		return "", err
	}
	identity := strings.Join([]string{workspaceID, gitRoot, agentID, conversationKind, conversationID}, "\x00")
	sum := sha256.Sum256([]byte(identity))
	return filepath.Join(PersistentLocalWorktreesRoot(workspacesRoot), hex.EncodeToString(sum[:16])), nil
}

func persistentLocalWorktreePath(entryRoot string) string {
	return filepath.Join(entryRoot, localWorktreeDirName)
}

// A killed preparation helper cannot run rollback. Without a published state
// record we cannot prove that a checkout is disposable, even if Git still has
// its "initializing" lock. Preserve it, including its branch and dirty files,
// and repair Git's backlink before allowing a fresh checkout at the stable key.
// Caller holds the repository lock. Hidden recovery entries are excluded from GC.
func preserveInterruptedPersistentWorktree(gitRoot, entryRoot string, logger *slog.Logger) error {
	archive, err := os.MkdirTemp(filepath.Dir(entryRoot), ".interrupted-"+filepath.Base(entryRoot)+"-")
	if err != nil {
		return err
	}
	savedEntry := filepath.Join(archive, "entry")
	if err := os.Rename(entryRoot, savedEntry); err != nil {
		_ = os.Remove(archive)
		return fmt.Errorf("preserve interrupted persistent worktree: %w", err)
	}
	savedPath := persistentLocalWorktreePath(savedEntry)
	if _, err := os.Lstat(filepath.Join(savedPath, ".git")); err == nil {
		if out, err := runGit(gitRoot, "worktree", "repair", savedPath); err != nil {
			return fmt.Errorf("repair interrupted worktree saved at %s: %s: %w", savedPath, strings.TrimSpace(out), err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect interrupted worktree saved at %s: %w", savedPath, err)
	}
	if logger != nil {
		logger.Warn("execenv: preserved persistent worktree without state; rebuilding checkout", "recovery_path", savedPath)
	}
	return nil
}

func readPersistentLocalWorktreeRecord(entryRoot string) (PersistentLocalWorktreeRecord, error) {
	data, err := os.ReadFile(filepath.Join(entryRoot, persistentLocalWorktreeStateFile))
	if err != nil {
		return PersistentLocalWorktreeRecord{}, err
	}
	var record PersistentLocalWorktreeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return PersistentLocalWorktreeRecord{}, fmt.Errorf("decode persistent local worktree state: %w", err)
	}
	record.EntryRoot = entryRoot
	if record.Version != persistentLocalWorktreeStateVersion || record.WorkspaceID == "" || record.AgentID == "" ||
		record.ConversationID == "" || record.GitRoot == "" || record.WorktreePath == "" || record.WorkDir == "" || record.Branch == "" || record.Provider == "" {
		return PersistentLocalWorktreeRecord{}, errors.New("persistent local worktree state is incomplete or has an unsupported version")
	}
	if record.ConversationKind != string(GCKindIssue) && record.ConversationKind != string(GCKindChat) && record.ConversationKind != string(GCKindDoc) {
		return PersistentLocalWorktreeRecord{}, fmt.Errorf("persistent local worktree has unsupported conversation kind %q", record.ConversationKind)
	}
	wantPath := persistentLocalWorktreePath(entryRoot)
	if filepath.Clean(record.WorktreePath) != filepath.Clean(wantPath) {
		return PersistentLocalWorktreeRecord{}, fmt.Errorf("persistent local worktree path %q does not match entry %q", record.WorktreePath, wantPath)
	}
	rel, err := filepath.Rel(record.WorktreePath, record.WorkDir)
	if err != nil || !filepath.IsLocal(rel) {
		return PersistentLocalWorktreeRecord{}, fmt.Errorf("persistent work dir %q is outside worktree %q", record.WorkDir, record.WorktreePath)
	}
	return record, nil
}

func writePersistentLocalWorktreeRecord(entryRoot string, record PersistentLocalWorktreeRecord) error {
	if err := os.MkdirAll(entryRoot, 0o700); err != nil {
		return fmt.Errorf("create persistent local worktree entry: %w", err)
	}
	record.Version = persistentLocalWorktreeStateVersion
	record.EntryRoot = ""
	record.LastUsedAt = time.Now().UTC()
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encode persistent local worktree state: %w", err)
	}
	tmp, err := os.CreateTemp(entryRoot, ".state-*")
	if err != nil {
		return fmt.Errorf("create persistent local worktree state: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(entryRoot, persistentLocalWorktreeStateFile)); err != nil {
		return fmt.Errorf("publish persistent local worktree state: %w", err)
	}
	return nil
}

func (w *LocalWorktree) persistRecord() error {
	if w == nil || !w.Persistent || w.PersistentEntryRoot == "" {
		return nil
	}
	return writePersistentLocalWorktreeRecord(w.PersistentEntryRoot, PersistentLocalWorktreeRecord{
		WorkspaceID:             w.owner.WorkspaceID,
		AgentID:                 w.owner.AgentID,
		ConversationID:          w.owner.ConversationID,
		ConversationKind:        w.PersistentConversationKind,
		GitRoot:                 w.GitRoot,
		WorktreePath:            w.Path,
		WorkDir:                 w.WorkDir,
		Branch:                  w.Branch,
		Provider:                w.PersistentProvider,
		Materialization:         w.Materialization,
		MaterializationFallback: w.MaterializationFallback,
	})
}

func (w *LocalWorktree) markPendingLeftoverCleanup() error {
	record, err := readPersistentLocalWorktreeRecord(w.PersistentEntryRoot)
	if err != nil {
		return err
	}
	record.PendingLeftoverCleanup = true
	return writePersistentLocalWorktreeRecord(w.PersistentEntryRoot, record)
}

// Missing subdirectories can be materialized by the user-state replay. Check
// their nearest existing ancestor too, so a symlink cannot redirect cleanup or
// injection outside this checkout.
func validatePersistentWorkDir(worktree, dir string) error {
	root, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		return err
	}
	for {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			rel, err := filepath.Rel(root, resolved)
			if err != nil || !filepath.IsLocal(rel) {
				return fmt.Errorf("execenv: persistent workdir escapes checkout: %s", dir)
			}
			return nil
		}
		if !os.IsNotExist(err) || filepath.Dir(dir) == dir {
			return err
		}
		if _, statErr := os.Lstat(dir); statErr == nil {
			return fmt.Errorf("execenv: persistent workdir cannot be resolved: %s: %w", dir, err)
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
		dir = filepath.Dir(dir)
	}
}

func cleanupPersistentLocalWorktreeArtifacts(entryRoot, workDir, provider string) error {
	var errs []error
	if err := CleanupRuntimeConfig(workDir, provider); err != nil {
		errs = append(errs, err)
	}
	if err := CleanupSidecars(entryRoot); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ListPersistentLocalWorktrees returns only fully published, structurally
// valid records. Invalid entries are preserved for operator inspection; GC
// must never turn malformed provenance into permission to delete code.
func ListPersistentLocalWorktrees(workspacesRoot string, logger *slog.Logger) []PersistentLocalWorktreeRecord {
	root := PersistentLocalWorktreesRoot(workspacesRoot)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	records := make([]PersistentLocalWorktreeRecord, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		entryRoot := filepath.Join(root, entry.Name())
		record, err := readPersistentLocalWorktreeRecord(entryRoot)
		if err != nil {
			if logger != nil {
				logger.Warn("execenv: skip invalid persistent local worktree record", "entry", entryRoot, "error", err)
			}
			continue
		}
		records = append(records, record)
	}
	return records
}

// PersistentWorktreeOperatorError means GC cannot prove a persistent checkout
// disposable and will keep skipping it until an operator performs Action.
type PersistentWorktreeOperatorError struct {
	EntryRoot string
	Reason    string
	Action    string
}

func (e *PersistentWorktreeOperatorError) Error() string {
	return fmt.Sprintf("persistent local worktree %s needs operator action: %s; %s", e.EntryRoot, e.Reason, e.Action)
}

// persistentWorktreeRepositoryPresent detects a checkout whose repository was
// deleted or whose worktree registration was removed underneath it. Git then
// reports no branch at all, and nothing can be checkpointed: the checkout is
// the only remaining copy of its files, so removal is left to an operator.
func persistentWorktreeRepositoryPresent(record PersistentLocalWorktreeRecord) error {
	gone := func(reason string) error {
		return &PersistentWorktreeOperatorError{
			EntryRoot: record.EntryRoot,
			Reason:    reason,
			Action: fmt.Sprintf("its branch %q cannot be recovered by GC; copy out anything still needed from %s, then run `rm -rf %s`",
				record.Branch, shellQuote(record.WorktreePath), shellQuote(record.EntryRoot)),
		}
	}
	if _, err := os.Stat(record.GitRoot); errors.Is(err, os.ErrNotExist) {
		return gone(fmt.Sprintf("repository %s no longer exists", record.GitRoot))
	} else if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(record.WorktreePath, ".git"))
	if err != nil {
		// A .git directory or an unreadable link is left to the git checks.
		return nil
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return nil
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(record.WorktreePath, gitdir)
	}
	if _, err := os.Stat(gitdir); errors.Is(err, os.ErrNotExist) {
		return gone(fmt.Sprintf("worktree registration %s no longer exists in repository %s", gitdir, record.GitRoot))
	}
	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RemovePersistentLocalWorktree checkpoints any recoverable edits, unregisters
// the linked worktree, and removes its daemon record. The branch is deliberately
// retained as the conversation's delivered artifact.
func RemovePersistentLocalWorktree(record PersistentLocalWorktreeRecord, logger *slog.Logger) error {
	current, err := readPersistentLocalWorktreeRecord(record.EntryRoot)
	if err != nil {
		return err
	}
	if current.WorkspaceID != record.WorkspaceID || current.AgentID != record.AgentID ||
		current.ConversationID != record.ConversationID || current.GitRoot != record.GitRoot || current.Branch != record.Branch {
		return errors.New("persistent local worktree identity changed before cleanup")
	}

	lease, err := lockGitRoot(current.GitRoot, gitSection{Op: "remove_persistent"}, logger)
	if err != nil {
		return err
	}
	defer lease.unlock()

	if _, err := os.Stat(current.WorktreePath); errors.Is(err, os.ErrNotExist) {
		return os.RemoveAll(current.EntryRoot)
	} else if err != nil {
		return err
	}
	if err := persistentWorktreeRepositoryPresent(current); err != nil {
		return err
	}
	if err := cleanupPersistentLocalWorktreeArtifacts(current.EntryRoot, current.WorkDir, current.Provider); err != nil {
		return fmt.Errorf("clean persistent local worktree runtime artifacts: %w", err)
	}
	branch, err := runGitTrimmed(current.WorktreePath, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || branch != current.Branch {
		head := branch
		if head == "" {
			head = "detached HEAD"
		}
		return &PersistentWorktreeOperatorError{
			EntryRoot: current.EntryRoot,
			Reason:    fmt.Sprintf("checkout is on %s, expected branch %q", head, current.Branch),
			Action: fmt.Sprintf("save any commits made off the branch, then run `git -C %s switch %s`; the next GC cycle checkpoints and removes it",
				shellQuote(current.WorktreePath), shellQuote(current.Branch)),
		}
	}
	if unmerged, err := unmergedCheckoutPaths(current.WorktreePath); err != nil {
		return err
	} else if len(unmerged) > 0 {
		return fmt.Errorf("persistent local worktree has unresolved merges in %s", quotedPaths(unmerged))
	}
	// Removing the checkout would delete the only copy of a nested repository.
	if err := setAsideNestedRepositories(current.WorktreePath, current.EntryRoot, logger); err != nil {
		return fmt.Errorf("set aside nested repositories before persistent worktree cleanup: %w", err)
	}
	if err := (&LocalWorktree{GitRoot: current.GitRoot, Path: current.WorktreePath}).saveSubmodules(); err != nil {
		return fmt.Errorf("checkpoint submodules before persistent worktree cleanup: %w", err)
	}
	if dirty, err := worktreeIsDirty(current.WorktreePath); err != nil {
		return err
	} else if dirty {
		if current.PendingLeftoverCleanup {
			return fmt.Errorf("persistent worktree %s has interrupted leftover cleanup; inspect its saved refs before removal", current.WorktreePath)
		}
		if _, err := commitEverything(current.WorktreePath, "chore(agent): recovered changes before persistent worktree cleanup", false); err != nil {
			return fmt.Errorf("checkpoint persistent local worktree before cleanup: %w", err)
		}
	}
	if err := removeLocalWorktreeDir(current.GitRoot, current.WorktreePath, logger); err != nil {
		return err
	}
	return os.RemoveAll(current.EntryRoot)
}
