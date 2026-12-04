package execenv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	lifecycleWorkspace = "11112222-3333-4444-5555-000000000001"
	lifecycleAgent     = "11112222-3333-4444-5555-000000000002"
	lifecycleIssue     = "11112222-3333-4444-5555-000000000003"
)

func archivedForTest(context.Context, string, string) error { return nil }

func lifecycleParams() CodexConversationHomeParams {
	return CodexConversationHomeParams{Profile: "test", WorkspaceID: lifecycleWorkspace, TaskID: "first",
		Task: TaskContextForEnv{AgentID: lifecycleAgent, IssueID: lifecycleIssue}}
}

func lifecycleIdentity() CodexConversationIdentity {
	return CodexConversationIdentity{WorkspaceID: lifecycleWorkspace, AgentID: lifecycleAgent, Kind: "issue", ID: lifecycleIssue}
}

// boundConversation claims, binds and releases one conversation, leaving a
// resumable home on disk.
func boundConversation(t *testing.T) (root, home string) {
	t.Helper()
	lease, err := ClaimCodexConversationHome(lifecycleParams())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lease.Home(), "state_5.sqlite"), []byte("provider state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := lease.BindSession("thread"); err != nil {
		t.Fatal(err)
	}
	root, home = lease.root, lease.Home()
	lease.Release()
	return root, home
}

func TestClaimRecordsCodexConversationIdentity(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	root, _ := boundConversation(t)
	convs, err := ListCodexConversations("test")
	if err != nil {
		t.Fatal(err)
	}
	if len(convs) != 1 || convs[0].Root != root || convs[0].Identity == nil || *convs[0].Identity != lifecycleIdentity() {
		t.Fatalf("conversations = %+v, want identity of %s", convs, root)
	}
}

func TestReclaimCodexConversationRetiredAndIdle(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	root, _ := boundConversation(t)
	id := lifecycleIdentity()

	if ok, _, err := ReclaimCodexConversation(context.Background(), root, &id, time.Hour, time.Now(), archivedForTest); ok || err != nil {
		t.Fatalf("reclaimed a recently used conversation: ok=%v err=%v", ok, err)
	}
	ok, freed, err := ReclaimCodexConversation(context.Background(), root, &id, time.Hour, time.Now().Add(48*time.Hour), archivedForTest)
	if !ok || err != nil {
		t.Fatalf("retired idle conversation kept: ok=%v err=%v", ok, err)
	}
	if freed < int64(len("provider state")) {
		t.Fatalf("bytes freed = %d, want at least the provider state", freed)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("conversation root still exists: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Dir(root))
	if len(entries) != 0 {
		t.Fatalf("namespace not empty after reclaim: %v", entries)
	}

	// A later run for the same conversation starts over in a new root.
	lease, err := ClaimCodexConversationHome(lifecycleParams())
	if err != nil || lease == nil {
		t.Fatalf("claim after reclaim: %v", err)
	}
	defer lease.Release()
	if lease.root != root {
		t.Fatalf("new claim root = %s, want canonical %s", lease.root, root)
	}
}

func TestReclaimCodexConversationKeepsQuarantinedAndBusy(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	id := lifecycleIdentity()
	later := time.Now().Add(48 * time.Hour)

	lease, err := ClaimCodexConversationHome(lifecycleParams())
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := ReclaimCodexConversation(context.Background(), lease.root, &id, time.Hour, later, archivedForTest); ok {
		t.Fatal("reclaimed a conversation whose lease is held")
	}
	if err := lease.BindSession("thread"); err != nil {
		t.Fatal(err)
	}
	lease.Quarantine()
	if _, err := os.Lstat(filepath.Join(lease.root, "active.json")); err != nil {
		t.Fatalf("quarantine lost active.json: %v", err)
	}
	if ok, _, _ := ReclaimCodexConversation(context.Background(), lease.root, &id, time.Hour, later, archivedForTest); ok {
		t.Fatal("reclaimed a quarantined conversation")
	}
	if _, err := os.Stat(lease.Home()); err != nil {
		t.Fatalf("quarantined home lost: %v", err)
	}
}

func TestReclaimCodexConversationWithoutLifecycleNeedsNoBindings(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	later := time.Now().Add(48 * time.Hour)
	root, home := boundConversation(t)
	if ok, _, _ := ReclaimCodexConversation(context.Background(), root, nil, time.Hour, later, archivedForTest); ok {
		t.Fatal("reclaimed a resumable conversation without a retired owner")
	}
	p := lifecycleParams()
	p.ResumeSessionID = "thread"
	resumed, err := ClaimCodexConversationHome(p)
	if err != nil || resumed == nil || resumed.Home() != home {
		t.Fatalf("resume after GC pass: lease=%v err=%v", resumed, err)
	}
	resumed.Release()

	// A conversation that never bound a session cannot be resumed from.
	other := lifecycleParams()
	other.Task.IssueID = "11112222-3333-4444-5555-000000000009"
	lease, err := ClaimCodexConversationHome(other)
	if err != nil {
		t.Fatal(err)
	}
	unbound := lease.root
	if err := os.WriteFile(filepath.Join(lease.Home(), "session_index.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lease.Release()
	if ok, _, err := ReclaimCodexConversation(context.Background(), unbound, nil, time.Hour, later, archivedForTest); !ok || err != nil {
		t.Fatalf("idle unbound conversation kept: ok=%v err=%v", ok, err)
	}
}

func TestReclaimCodexConversationRejectsChangedIdentity(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	root, _ := boundConversation(t)
	wrong := lifecycleIdentity()
	wrong.ID = "11112222-3333-4444-5555-000000000009"
	if ok, _, err := ReclaimCodexConversation(context.Background(), root, &wrong, time.Hour, time.Now().Add(48*time.Hour), archivedForTest); ok || err == nil {
		t.Fatalf("reclaimed with mismatched identity: ok=%v err=%v", ok, err)
	}
}

func TestRecoverCodexConversationIdentityFromRollout(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	root, home := boundConversation(t)
	if err := os.Remove(filepath.Join(root, codexConversationIdentityFile)); err != nil {
		t.Fatal(err)
	}
	sessions := filepath.Join(home, "sessions", "2026", "11", "24")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(sessions, "rollout-2026-11-24T02-42-20-x.jsonl")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(rollout, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// IDs that do not reproduce the directory digest are never accepted.
	write(`{"type":"user","text":"You are agent ` + lifecycleAgent + `, issue 11112222-3333-4444-5555-000000000009"}`)
	if id, err := RecoverCodexConversationIdentity(root, []string{lifecycleWorkspace}); id != nil || err != nil {
		t.Fatalf("misleading transcript produced identity %+v (err %v)", id, err)
	}

	write(`{"type":"user","text":"Agent ID: ` + strings.ToUpper(lifecycleAgent) + `. Your assigned issue ID is: ` + lifecycleIssue + `"}`)
	id, err := RecoverCodexConversationIdentity(root, []string{"11112222-3333-4444-5555-00000000000f", lifecycleWorkspace})
	if err != nil || id == nil || *id != lifecycleIdentity() {
		t.Fatalf("recovered %+v (err %v), want %+v", id, err, lifecycleIdentity())
	}
	convs, err := ListCodexConversations("test")
	if err != nil || len(convs) != 1 || convs[0].Identity == nil {
		t.Fatalf("recovered identity not persisted: %+v %v", convs, err)
	}
}

func TestRemoveDetachedCodexConversations(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	root, _ := boundConversation(t)
	detached := filepath.Join(filepath.Dir(root), codexConversationReclaimDir+filepath.Base(root)+"-0011223344556677")
	if err := os.Rename(root, detached); err != nil {
		t.Fatal(err)
	}
	if n, freed := RemoveDetachedCodexConversations("test", testLogger()); n != 1 || freed == 0 {
		t.Fatalf("removed=%d freed=%d, want the detached conversation", n, freed)
	}
	if _, err := os.Lstat(detached); !os.IsNotExist(err) {
		t.Fatalf("detached conversation retained: %v", err)
	}
}

func TestReclaimCodexConversationIgnoresProviderFileReads(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	root, home := boundConversation(t)
	old := time.Now().Add(-48 * time.Hour)
	for _, path := range []string{filepath.Join(root, "lease.lock"), filepath.Join(root, "bindings"), filepath.Join(root, "bindings", codexStateDigest("thread")+".json")} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	// Opening the provider database elsewhere creates fresh WAL files.
	if err := os.WriteFile(filepath.Join(home, "state_5.sqlite-wal"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	id := lifecycleIdentity()
	if ok, _, err := ReclaimCodexConversation(context.Background(), root, &id, 24*time.Hour, time.Now(), archivedForTest); !ok || err != nil {
		t.Fatalf("provider file access kept an idle conversation: ok=%v err=%v", ok, err)
	}
}

func TestReclaimCodexConversationRequiresArchiveConfirmation(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	root, home := boundConversation(t)
	id := lifecycleIdentity()
	later := time.Now().Add(48 * time.Hour)

	for name, verify := range map[string]CodexArchiveVerifier{
		"no verifier": nil,
		"rejected":    func(context.Context, string, string) error { return errors.New("not archived") },
	} {
		ok, _, err := ReclaimCodexConversation(context.Background(), root, &id, time.Hour, later, verify)
		if ok || !errors.Is(err, ErrCodexArchiveUnverified) {
			t.Fatalf("%s: ok=%v err=%v, want unverified and kept", name, ok, err)
		}
		if _, err := os.Stat(home); err != nil {
			t.Fatalf("%s: unarchived home deleted: %v", name, err)
		}
	}

	var gotRelative, gotAnchor string
	verify := func(_ context.Context, relative, anchor string) error {
		// The verifier runs while GC holds the conversation lock.
		if _, err := lockCodexConversation(root); !errors.Is(err, ErrCodexConversationBusy) {
			t.Errorf("verifier ran without the conversation lock: %v", err)
		}
		gotRelative, gotAnchor = relative, anchor
		return nil
	}
	if ok, _, err := ReclaimCodexConversation(context.Background(), root, &id, time.Hour, later, verify); !ok || err != nil {
		t.Fatalf("confirmed conversation kept: ok=%v err=%v", ok, err)
	}
	wantAnchor := filepath.Join(home, "state_5.sqlite")
	wantRelative := filepath.ToSlash(strings.TrimPrefix(wantAnchor, filepath.Dir(filepath.Dir(root))+string(filepath.Separator)))
	if gotAnchor != wantAnchor || gotRelative != wantRelative {
		t.Fatalf("verifier got (%q, %q), want (%q, %q)", gotRelative, gotAnchor, wantRelative, wantAnchor)
	}
}

func TestPruneCodexConversationGenerationsRequireArchiveConfirmation(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	p := lifecycleParams()
	lease, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lease.Home(), "state_5.sqlite"), []byte("bound"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := lease.BindSession("thread"); err != nil {
		t.Fatal(err)
	}
	if err := lease.StartFreshGeneration(); err != nil {
		t.Fatal(err)
	}
	unbound := lease.Home()
	lease.Release()
	later := time.Now().Add(48 * time.Hour)
	rejected := func(context.Context, string, string) error { return errors.New("not archived") }
	for _, verify := range []CodexArchiveVerifier{nil, rejected} {
		removed, unverified, _ := PruneCodexConversationHomes(context.Background(), p.Profile, time.Hour, later, verify, testLogger())
		if removed != 0 || unverified != 1 {
			t.Fatalf("removed=%d unverified=%d, want the unarchived generation kept and counted", removed, unverified)
		}
		if _, err := os.Stat(unbound); err != nil {
			t.Fatalf("unarchived generation deleted: %v", err)
		}
	}
	if removed, _, _ := PruneCodexConversationHomes(context.Background(), p.Profile, time.Hour, later, archivedForTest, testLogger()); removed != 1 {
		t.Fatalf("removed=%d after confirmation, want 1", removed)
	}
}
