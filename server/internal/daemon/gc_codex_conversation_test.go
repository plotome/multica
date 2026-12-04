package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func archivedForGCTest(context.Context, string, string) error { return nil }

const gcConversationWorkspace = "11112222-3333-4444-5555-000000000001"

// claimAgedConversation leaves one bound, released conversation whose state
// was last touched two days ago.
func claimAgedConversation(t *testing.T, profile, issueID string) (root, home string) {
	t.Helper()
	lease, err := execenv.ClaimCodexConversationHome(execenv.CodexConversationHomeParams{
		Profile: profile, WorkspaceID: gcConversationWorkspace, TaskID: "task-" + issueID,
		Task: execenv.TaskContextForEnv{AgentID: "11112222-3333-4444-5555-000000000002", IssueID: issueID},
	})
	if err != nil || lease == nil {
		t.Fatalf("claim: %v", err)
	}
	home = lease.Home()
	if err := os.WriteFile(filepath.Join(home, "state_5.sqlite"), []byte("provider state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := lease.BindSession("thread-" + issueID); err != nil {
		t.Fatal(err)
	}
	lease.Release()
	root = filepath.Dir(filepath.Dir(home))
	old := time.Now().Add(-48 * time.Hour)
	if err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, old, old)
	}); err != nil {
		t.Fatal(err)
	}
	return root, home
}

func TestPruneCodexConversationsFollowsIssueLifecycle(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	doneIssue := "11112222-3333-4444-5555-00000000000a"
	openIssue := "11112222-3333-4444-5555-00000000000b"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/daemon/workspaces/"+gcConversationWorkspace+"/issues/gc-check", func(w http.ResponseWriter, _ *http.Request) {
		// The done issue was edited an hour ago; only its conversation's own
		// activity decides when it is reclaimed.
		_ = json.NewEncoder(w).Encode(issueGCBatchResponse{Issues: []IssueGCCheckResult{
			{ID: doneIssue, Found: true, Status: "done", UpdatedAt: time.Now().Add(-time.Hour)},
			{ID: openIssue, Found: true, Status: "in_progress", UpdatedAt: time.Now().Add(-48 * time.Hour)},
		}})
	})
	d := newGCTestDaemon(t, mux)
	d.cfg.Profile = "gc-test"
	d.cfg.GCCodexSessionTTL = 24 * time.Hour
	doneRoot, _ := claimAgedConversation(t, d.cfg.Profile, doneIssue)
	_, openHome := claimAgedConversation(t, d.cfg.Profile, openIssue)

	stats := &gcStats{}
	d.pruneCodexConversations(t.Context(), archivedForGCTest, stats)

	if stats.codexHomesReclaimed != 1 || stats.codexHomeBytesReclaimed < int64(len("provider state")) || stats.bytesReclaimed != stats.codexHomeBytesReclaimed {
		t.Fatalf("stats = homes %d, home bytes %d, bytes %d", stats.codexHomesReclaimed, stats.codexHomeBytesReclaimed, stats.bytesReclaimed)
	}
	if _, err := os.Lstat(doneRoot); !os.IsNotExist(err) {
		t.Fatalf("done issue conversation retained: %v", err)
	}
	if _, err := os.Stat(openHome); err != nil {
		t.Fatalf("in-progress issue conversation lost: %v", err)
	}

	// Its session still resumes after the GC pass.
	lease, err := execenv.ClaimCodexConversationHome(execenv.CodexConversationHomeParams{
		Profile: d.cfg.Profile, WorkspaceID: gcConversationWorkspace, TaskID: "next", ResumeSessionID: "thread-" + openIssue,
		Task: execenv.TaskContextForEnv{AgentID: "11112222-3333-4444-5555-000000000002", IssueID: openIssue},
	})
	if err != nil || lease == nil || lease.Home() != openHome {
		t.Fatalf("resume after GC: lease=%v err=%v", lease, err)
	}
	lease.Release()
}

func TestPruneCodexConversationsKeepsConversationOnFailedIssueCheck(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	issue := "11112222-3333-4444-5555-00000000000c"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/daemon/workspaces/"+gcConversationWorkspace+"/issues/gc-check", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"unavailable"}`, http.StatusServiceUnavailable)
	})
	d := newGCTestDaemon(t, mux)
	d.cfg.Profile = "gc-test"
	d.cfg.GCCodexSessionTTL = 24 * time.Hour
	_, home := claimAgedConversation(t, d.cfg.Profile, issue)

	stats := &gcStats{}
	d.pruneCodexConversations(t.Context(), archivedForGCTest, stats)
	if stats.codexHomesReclaimed != 0 {
		t.Fatalf("reclaimed %d conversations without a lifecycle answer", stats.codexHomesReclaimed)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("conversation lost: %v", err)
	}
}

func TestPrunePersistentLocalWorktreesIgnoresParentUpdatedAt(t *testing.T) {
	issueID := "11112222-3333-4444-5555-00000000000d"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/daemon/issues/"+issueID+"/gc-check", func(w http.ResponseWriter, _ *http.Request) {
		// A bulk edit touched the closed issue an hour ago.
		_ = json.NewEncoder(w).Encode(IssueGCStatus{Status: "done", UpdatedAt: time.Now().Add(-time.Hour)})
	})
	d := newGCTestDaemon(t, mux)
	d.cfg.GCPersistentLocalWorktreeTTL = 24 * time.Hour
	_, record := createPersistentGCWorktree(t, d, string(execenv.GCKindIssue), issueID)

	stats := &gcStats{}
	d.prunePersistentLocalWorktrees(t.Context(), stats)
	if stats.persistentWorktreesReclaimed != 1 {
		t.Fatalf("persistentWorktreesReclaimed = %d, want 1", stats.persistentWorktreesReclaimed)
	}
	if _, err := os.Stat(record.EntryRoot); !os.IsNotExist(err) {
		t.Fatalf("persistent entry still exists: %v", err)
	}
}

func TestPrunePersistentLocalWorktreesReportsDeletedRepository(t *testing.T) {
	issueID := "11112222-3333-4444-5555-00000000000e"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/daemon/issues/"+issueID+"/gc-check", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(IssueGCStatus{Status: "done", UpdatedAt: time.Now().Add(-48 * time.Hour)})
	})
	d := newGCTestDaemon(t, mux)
	d.cfg.GCPersistentLocalWorktreeTTL = 24 * time.Hour
	repo, record := createPersistentGCWorktree(t, d, string(execenv.GCKindIssue), issueID)
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}

	stats := &gcStats{}
	d.prunePersistentLocalWorktrees(t.Context(), stats)
	if stats.persistentWorktreesReclaimed != 0 {
		t.Fatal("removed the only remaining copy of a checkout whose repository is gone")
	}
	if len(stats.persistentWorktreeActions) != 1 || !strings.Contains(stats.persistentWorktreeActions[0], "rm -rf '"+record.EntryRoot+"'") {
		t.Fatalf("actions = %q, want an rm command for %s", stats.persistentWorktreeActions, record.EntryRoot)
	}
	if _, err := os.Stat(record.WorktreePath); err != nil {
		t.Fatalf("checkout removed: %v", err)
	}
	var opErr *execenv.PersistentWorktreeOperatorError
	if err := execenv.RemovePersistentLocalWorktree(record, nil); !errors.As(err, &opErr) {
		t.Fatalf("RemovePersistentLocalWorktree error = %v, want operator error", err)
	}
}

func writeFakeArchiveVerifier(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "verify.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexArchiveVerifierAcceptsOnlyConfirmedReceipts(t *testing.T) {
	expect := map[string]string{"schema": "archive.v2", "backend": "remote"}
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"confirmed", `echo progress; echo '{"schema":"archive.v2","archived":true,"backend":"remote"}'`, true},
		{"not archived", `echo '{"schema":"archive.v2","archived":false,"backend":"remote"}'`, false},
		{"archived as string", `echo '{"schema":"archive.v2","archived":"true","backend":"remote"}'`, false},
		{"wrong backend", `echo '{"schema":"archive.v2","archived":true,"backend":"cache"}'`, false},
		{"missing schema", `echo '{"archived":true,"backend":"remote"}'`, false},
		{"non-zero exit", `echo '{"schema":"archive.v2","archived":true,"backend":"remote"}'; exit 1`, false},
		{"not json", `echo archived`, false},
		{"timeout", `sleep 5; echo '{"schema":"archive.v2","archived":true,"backend":"remote"}'`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newGCTestDaemon(t, http.NewServeMux())
			d.cfg.GCCodexArchiveVerifyCommand = []string{writeFakeArchiveVerifier(t, tc.body), "verify", "source"}
			d.cfg.GCCodexArchiveVerifyExpect = expect
			d.cfg.GCCodexArchiveVerifyTimeout = 500 * time.Millisecond
			err := d.codexArchiveVerifier()(t.Context(), "ns/conv/generations/g/state_5.sqlite", "/abs/state_5.sqlite")
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestCodexArchiveVerifierPassesAnchorAndIsOffWhenUnset(t *testing.T) {
	d := newGCTestDaemon(t, http.NewServeMux())
	if d.codexArchiveVerifier() != nil {
		t.Fatal("verifier enabled without configuration")
	}
	args := filepath.Join(t.TempDir(), "args")
	d.cfg.GCCodexArchiveVerifyCommand = []string{writeFakeArchiveVerifier(t, `printf '%s\n' "$@" > `+args+`; echo '{"archived":true}'`), "verify", "source"}
	if err := d.codexArchiveVerifier()(t.Context(), "rel/path", "/abs/path"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(args)
	if err != nil || string(got) != "verify\nsource\nrel/path\n/abs/path\n" {
		t.Fatalf("verifier args = %q (%v)", got, err)
	}
}

func TestPruneCodexConversationsKeepsUnarchivedConversation(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	issue := "11112222-3333-4444-5555-00000000000f"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/daemon/workspaces/"+gcConversationWorkspace+"/issues/gc-check", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(issueGCBatchResponse{Issues: []IssueGCCheckResult{{ID: issue, Found: true, Status: "done"}}})
	})
	d := newGCTestDaemon(t, mux)
	d.cfg.Profile = "gc-test"
	d.cfg.GCCodexSessionTTL = 24 * time.Hour
	_, home := claimAgedConversation(t, d.cfg.Profile, issue)

	stats := &gcStats{}
	d.pruneCodexConversations(t.Context(), d.codexArchiveVerifier(), stats)
	if stats.codexHomesReclaimed != 0 || stats.codexConversationsUnverified != 1 {
		t.Fatalf("reclaimed=%d unverified=%d, want kept and counted", stats.codexHomesReclaimed, stats.codexConversationsUnverified)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("unarchived conversation deleted: %v", err)
	}
}
