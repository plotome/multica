package execenv

import (
	"context"
	"encoding/json"
	"runtime"

	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCodexConversationHomeFreshGenerationKeepsLeaseAndBindings(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	p := conversationHomeParams()
	lease, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	old := lease.Home()
	if err := lease.BindSession("old-session"); err != nil {
		t.Fatal(err)
	}
	if err := lease.StartFreshGeneration(); err != nil {
		t.Fatal(err)
	}
	if lease.Home() == old {
		t.Fatal("fresh retry reused old home")
	}
	if _, err := ClaimCodexConversationHome(p); err == nil {
		t.Fatal("generation transition dropped conversation lock")
	}
	if err := lease.BindSession("new-session"); err != nil {
		t.Fatal(err)
	}
	if err := lease.BindSession("old-session"); err == nil {
		t.Fatal("old binding was overwritten")
	}
	fresh := lease.Home()
	lease.Release()
	p.ResumeSessionID = "old-session"
	resumed, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Home() != old {
		t.Fatal("old session lost its home")
	}
	resumed.Release()
	p.ResumeSessionID = "new-session"
	resumed, err = ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Home() != fresh {
		t.Fatal("new session binding incorrect")
	}
	resumed.Release()
	if err := resumed.StartFreshGeneration(); err == nil {
		t.Fatal("rotation without a lease succeeded")
	}
}

func TestFreshCodexConversationHomeReturnsAllocatedSkillNames(t *testing.T) {
	shared := t.TempDir()
	t.Setenv("CODEX_HOME", shared)
	userSkill := filepath.Join(shared, "skills", "review-multica")
	if err := os.MkdirAll(userSkill, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userSkill, "SKILL.md"), []byte("user skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	lease, err := ClaimCodexConversationHome(conversationHomeParams())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	task := TaskContextForEnv{AgentSkills: []SkillContextForEnv{{Name: "review", Content: "first"}, {Name: "review", Content: "second"}}}
	for range 2 {
		if err := lease.StartFreshGeneration(); err != nil {
			t.Fatal(err)
		}
		names, err := PrepareFreshCodexConversationHome(lease.Home(), CodexHomeOptions{}, task, testLogger(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(names) != 2 || names[0] != "review" || names[1] != "review-multica-multica" {
			t.Fatalf("allocated skill names = %q", names)
		}
	}
}

func TestCodexConversationHomePreparationHelperTwoTurns(t *testing.T) {
	shared := t.TempDir()
	t.Setenv("CODEX_HOME", shared)
	t.Setenv("MULTICA_CODEX_MEMORY", "")
	if err := os.WriteFile(filepath.Join(shared, "config.toml"), []byte("model = \"first-model\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := conversationHomeParams()
	workspace := t.TempDir()
	workdir := t.TempDir()
	authHome := CodexMcpAuthHome(workspace, p.Task.AgentID)
	var firstHome, firstSkill string
	var firstSkillInfo os.FileInfo
	for round := 0; round < 2; round++ {
		lease, err := ClaimCodexConversationHome(p)
		if err != nil || lease == nil {
			t.Fatalf("claim: %v", err)
		}
		func() {
			defer lease.Release()
			params := PrepareParams{WorkspacesRoot: workspace, WorkspaceID: p.WorkspaceID, TaskID: p.TaskID,
				Provider: "codex", Profile: p.Profile, LocalWorkDir: workdir, CodexConversationHome: lease.Home(), CodexMcpAuthHome: authHome, Task: p.Task}
			params.Task.AgentSkills = []SkillContextForEnv{{Name: "test-skill", Content: "# Stable skill\n"}}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			env, err := PrepareIsolated(ctx, preparationHelperTestCommand(), params, testLogger())
			if err != nil {
				t.Fatal(err)
			}
			if env.CodexHome != lease.Home() || env.RootDir == filepath.Dir(env.CodexHome) {
				t.Fatal("state/execution roots not separated")
			}
			config, err := os.ReadFile(filepath.Join(env.CodexHome, "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			// The conversation keeps its home, but the login belongs to the agent.
			if !codexMcpCredentialsLinked(env.CodexHome, authHome) {
				t.Fatal("conversation home does not share the agent's MCP login")
			}
			if round == 0 {
				codexSetCredential(t, authHome, "canva", "agent-login")
			} else if !strings.Contains(readCredentials(t, env.CodexHome), "agent-login") {
				t.Fatal("second turn lost the agent's MCP login")
			}
			if round == 0 {
				firstHome = env.CodexHome
				firstSkill = filepath.Join(firstHome, "skills", "test-skill", "SKILL.md")
				firstSkillInfo, err = os.Stat(firstSkill)
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"goals_1.sqlite", "queue_1.sqlite", "thread_history_1.sqlite", "future_state.bin"} {
					if err := os.WriteFile(filepath.Join(firstHome, name), []byte("opaque provider fixture"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.MkdirAll(filepath.Join(firstHome, "shell_snapshots"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(firstHome, "shell_snapshots", "old.sh"), []byte("old task environment"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := lease.BindSession("thread"); err != nil {
					t.Fatal(err)
				}
			} else {
				if env.CodexHome != firstHome {
					t.Fatal("helper changed home")
				}
				fi, err := os.Stat(firstSkill)
				if err != nil {
					t.Fatal(err)
				}
				if !os.SameFile(firstSkillInfo, fi) || !fi.ModTime().Equal(firstSkillInfo.ModTime()) {
					t.Fatal("unchanged skill rewritten")
				}
				if !strings.Contains(string(config), "second-model") || strings.Contains(string(config), "first-model") {
					t.Fatal("stale config")
				}
				if _, err := os.Stat(filepath.Join(firstHome, "shell_snapshots", "old.sh")); !os.IsNotExist(err) {
					t.Fatal("old execution snapshot survived")
				}
				for _, name := range []string{"goals_1.sqlite", "queue_1.sqlite", "thread_history_1.sqlite", "future_state.bin"} {
					if b, err := os.ReadFile(filepath.Join(firstHome, name)); err != nil || string(b) != "opaque provider fixture" {
						t.Fatalf("provider state changed: %s", name)
					}
				}
				// Also exercise managed-workdir Reuse's helper path, not just Prepare.
				reused, err := ReuseIsolated(ctx, preparationHelperTestCommand(), ReuseParams{WorkspacesRoot: workspace, WorkDir: workdir, Provider: "codex", LocalDirectory: true, CodexConversationHome: lease.Home(), Task: params.Task}, testLogger())
				if err != nil || reused == nil || reused.CodexHome != firstHome {
					t.Fatalf("reuse failed: %v", err)
				}
			}
		}()
		p.TaskID, p.ResumeSessionID = "second", "thread"
		if err := os.WriteFile(filepath.Join(shared, "config.toml"), []byte("model = \"second-model\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCodexConversationHomeInvalidConfigFailsClosed(t *testing.T) {
	shared := t.TempDir()
	t.Setenv("CODEX_HOME", shared)
	lease, err := ClaimCodexConversationHome(conversationHomeParams())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := os.WriteFile(filepath.Join(shared, "config.toml"), []byte("[broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareCodexHomeWithOpts(lease.Home(), CodexHomeOptions{ConversationHome: true}, testLogger()); err == nil {
		t.Fatal("invalid config accepted")
	}
	lease.Release()
	if err := prepareCodexHomeWithOpts(lease.Home(), CodexHomeOptions{ConversationHome: true}, testLogger()); err == nil {
		t.Fatal("unleased home accepted")
	}
}

func conversationHomeParams() CodexConversationHomeParams {
	return CodexConversationHomeParams{Profile: "test", WorkspaceID: "workspace", TaskID: "first", Task: TaskContextForEnv{AgentID: "agent", IssueID: "issue"}}
}

func TestCodexConversationHomeContinuityAndReset(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	p := conversationHomeParams()
	a, err := ClaimCodexConversationHome(p)
	if err != nil || a == nil {
		t.Fatalf("first claim: %v", err)
	}
	if err := os.MkdirAll(a.Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	// Unknown future provider files must survive without a filename allowlist.
	state := filepath.Join(a.Home(), "future-provider-state")
	if err := os.WriteFile(state, []byte("opaque"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.BindSession("thread-1"); err != nil {
		t.Fatal(err)
	}
	firstHome := a.Home()
	a.Release()
	p.TaskID, p.ResumeSessionID = "second", "thread-1"
	b, err := ClaimCodexConversationHome(p)
	if err != nil || b == nil {
		t.Fatalf("resume: %v", err)
	}
	if b.Home() != firstHome {
		t.Fatal("home changed across task IDs")
	}
	if data, err := os.ReadFile(state); err != nil || string(data) != "opaque" {
		t.Fatalf("state lost: %v", err)
	}
	if _, err := ClaimCodexConversationHome(p); err == nil {
		t.Fatal("concurrent owner accepted")
	}
	b.Release()
	p.TaskID, p.ResumeSessionID = "reset", ""
	c, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if c.Home() == firstHome {
		t.Fatal("explicit fresh session reused old state")
	}
}

func TestCodexConversationHomeIsolationAndLegacy(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	base := conversationHomeParams()
	seen := map[string]bool{}
	for _, change := range []func(*CodexConversationHomeParams){
		func(p *CodexConversationHomeParams) {},
		func(p *CodexConversationHomeParams) { p.Profile = "other" },
		func(p *CodexConversationHomeParams) { p.WorkspaceID = "other" },
		func(p *CodexConversationHomeParams) { p.Task.AgentID = "other" },
		func(p *CodexConversationHomeParams) { p.Task.IssueID = "other" },
		func(p *CodexConversationHomeParams) { p.Task.IssueID = ""; p.Task.ChatSessionID = "issue" },
	} {
		p := base
		change(&p)
		lease, err := ClaimCodexConversationHome(p)
		if err != nil || lease == nil {
			t.Fatalf("claim: %v", err)
		}
		if seen[lease.Home()] {
			t.Fatal("identity collision")
		}
		seen[lease.Home()] = true
		lease.Release()
	}
	base.ResumeSessionID = "pre-upgrade-thread"
	if lease, err := ClaimCodexConversationHome(base); err != nil || lease != nil {
		t.Fatalf("legacy unexpectedly migrated: %v", err)
	}
	base.ResumeSessionID, base.Task.IssueID = "", ""
	if lease, err := ClaimCodexConversationHome(base); err != nil || lease != nil {
		t.Fatalf("unkeyed run persisted: %v", err)
	}
}

func TestCodexConversationHomeUncleanAndMissingFailClosed(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	p := conversationHomeParams()
	a, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.BindSession("thread"); err != nil {
		t.Fatal(err)
	}
	// Simulate a dead daemon without asserting its provider children are dead.
	releaseLockFile(a.lock)
	a.lock = nil
	if _, err := ClaimCodexConversationHome(p); err == nil {
		t.Fatal("unclean owner silently adopted")
	}
	if err := os.Remove(filepath.Join(a.root, "active.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(a.Home()); err != nil {
		t.Fatal(err)
	}
	p.ResumeSessionID = "thread"
	if _, err := ClaimCodexConversationHome(p); err == nil {
		t.Fatal("lost home silently replaced")
	}
}

func TestPruneCodexConversationHomes(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	p := conversationHomeParams()
	a, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.BindSession("thread"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(48 * time.Hour)
	if n, _, _ := PruneCodexConversationHomes(context.Background(), p.Profile, time.Hour, now, archivedForTest, testLogger()); n != 0 {
		t.Fatal("pruned active home")
	}
	a.Release()
	if n, _, _ := PruneCodexConversationHomes(context.Background(), "other", time.Hour, now, archivedForTest, testLogger()); n != 0 {
		t.Fatal("cross-profile GC")
	}
	if n, _, _ := PruneCodexConversationHomes(context.Background(), p.Profile, time.Hour, now, archivedForTest, testLogger()); n != 0 {
		t.Fatalf("pruned %d bound homes", n)
	}
	p.ResumeSessionID = "thread"
	resumed, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatalf("GC broke durable resume: %v", err)
	}
	defer resumed.Release()
	if resumed.Home() != a.Home() {
		t.Fatal("resume changed the bound home")
	}
}

func TestPruneCodexConversationHomesUnboundGeneration(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	p := conversationHomeParams()
	lease, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.BindSession("thread"); err != nil {
		t.Fatal(err)
	}
	bound := lease.Home()
	if err := os.WriteFile(filepath.Join(bound, "session_index.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := lease.StartFreshGeneration(); err != nil {
		t.Fatal(err)
	}
	unbound := lease.Home()
	lease.Release()
	if n, _, _ := PruneCodexConversationHomes(context.Background(), p.Profile, time.Hour, time.Now(), archivedForTest, testLogger()); n != 0 {
		t.Fatal("pruned recent unbound generation")
	}
	if n, _, _ := PruneCodexConversationHomes(context.Background(), p.Profile, time.Hour, time.Now().Add(48*time.Hour), archivedForTest, testLogger()); n != 1 {
		t.Fatalf("pruned %d homes, want only the expired unbound generation", n)
	}
	if _, err := os.Stat(bound); err != nil {
		t.Fatalf("bound home lost: %v", err)
	}
	if _, err := os.Stat(unbound); !os.IsNotExist(err) {
		t.Fatalf("unbound home retained: %v", err)
	}
}

func TestPruneCodexConversationHomesDamagedBindings(t *testing.T) {
	for _, kind := range []string{"invalid-json", "invalid-generation", "linked-binding", "missing-bindings", "linked-bindings", "unexpected-file"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("CODEX_HOME", t.TempDir())
			p := conversationHomeParams()
			lease, err := ClaimCodexConversationHome(p)
			if err != nil {
				t.Fatal(err)
			}
			home, root := lease.Home(), lease.root
			lease.Release()
			bindings := filepath.Join(root, "bindings")
			binding := filepath.Join(bindings, codexStateDigest("thread")+".json")
			switch kind {
			case "invalid-json":
				err = os.WriteFile(binding, []byte("{"), 0o600)
			case "invalid-generation":
				err = os.WriteFile(binding, []byte(`{"generation":"../outside"}`), 0o600)
			case "linked-binding":
				err = os.Symlink(filepath.Join(t.TempDir(), "missing"), binding)
			case "missing-bindings", "linked-bindings":
				err = os.Remove(bindings)
				if err == nil && kind == "linked-bindings" {
					err = os.Symlink(t.TempDir(), bindings)
				}
			case "unexpected-file":
				err = os.WriteFile(filepath.Join(bindings, "x"), []byte("unknown"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if n, _, _ := PruneCodexConversationHomes(context.Background(), p.Profile, time.Hour, time.Now().Add(48*time.Hour), archivedForTest, testLogger()); n != 0 {
				t.Fatal("GC deleted a home without trustworthy binding state")
			}
			if _, err := os.Stat(home); err != nil {
				t.Fatalf("home lost: %v", err)
			}
		})
	}
}

func TestCodexConversationHomeRejectsLinkedState(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	p := conversationHomeParams()
	lease, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.BindSession("thread"); err != nil {
		t.Fatal(err)
	}
	home := lease.Home()
	lease.Release()
	if err := os.Remove(home); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, home); err != nil {
		t.Skipf("symlink: %v", err)
	}
	p.ResumeSessionID = "thread"
	if _, err := ClaimCodexConversationHome(p); err == nil {
		t.Fatal("linked provider home accepted")
	}
	if n, _, _ := PruneCodexConversationHomes(context.Background(), p.Profile, time.Hour, time.Now().Add(48*time.Hour), archivedForTest, testLogger()); n != 0 {
		t.Fatal("GC followed linked home")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("GC removed external target")
	}
}

func TestCodexConversationHomeDocContinuityAndIsolation(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	p := conversationHomeParams()
	p.Task.DocID, p.Task.IssueID = p.Task.IssueID, ""
	first, err := ClaimCodexConversationHome(p)
	if err != nil || first == nil {
		t.Fatalf("claim doc home: lease=%v err=%v", first, err)
	}
	home := first.Home()
	if err := first.BindSession("doc-thread"); err != nil {
		t.Fatal(err)
	}
	first.Release()
	p.TaskID = "second"
	p.ResumeSessionID = "doc-thread"
	second, err := ClaimCodexConversationHome(p)
	if err != nil || second == nil {
		t.Fatalf("resume doc home: lease=%v err=%v", second, err)
	}
	if second.Home() != home {
		t.Fatalf("doc resume home = %q, want %q", second.Home(), home)
	}
	second.Release()
	for _, kind := range []string{"issue", "chat", "another-doc", "another-agent"} {
		t.Run(kind, func(t *testing.T) {
			other := p
			other.ResumeSessionID = ""
			switch kind {
			case "issue":
				other.Task.IssueID, other.Task.DocID = other.Task.DocID, ""
			case "chat":
				other.Task.ChatSessionID, other.Task.DocID = other.Task.DocID, ""
			case "another-doc":
				other.Task.DocID = "other-doc"
			case "another-agent":
				other.Task.AgentID = "other-agent"
			}
			lease, err := ClaimCodexConversationHome(other)
			if err != nil || lease == nil {
				t.Fatalf("claim isolated home: lease=%v err=%v", lease, err)
			}
			defer lease.Release()
			if lease.Home() == home {
				t.Fatal("doc home leaked across conversation identity")
			}
		})
	}
}

func TestCodexConversationHomeRecoversAfterMacReboot(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("automatic boot recovery is supported on macOS")
	}
	boot := localCodexBoot()
	if boot.Host == "" || boot.Session == "" {
		t.Fatal("could not read the host's boot identity")
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	p := conversationHomeParams()
	old, err := ClaimCodexConversationHome(p)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Release()
	if err := old.BindSession("interrupted-thread"); err != nil {
		t.Fatal(err)
	}
	// Model a reboot by dropping the old daemon's lock with its marker
	// still present and recording a different boot UUID for the same host.
	releaseLockFile(old.lock)
	old.lock = nil
	priorBoot := codexRecoveryBoot{Host: boot.Host, Session: uuid.NewString()}
	prior, err := json.Marshal(map[string]any{
		"task_id": p.TaskID, "daemon_pid": os.Getpid(), "boot": priorBoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(old.root, "active.json")
	if err := os.WriteFile(active, prior, 0o600); err != nil {
		t.Fatal(err)
	}
	p.TaskID, p.ResumeSessionID = "restarted-task", "interrupted-thread"
	next, err := ClaimCodexConversationHome(p)
	if err != nil || next == nil {
		t.Fatalf("post-reboot claim: lease=%v err=%v", next, err)
	}
	defer next.Release()
	if next.Home() != old.Home() {
		t.Fatal("reboot changed the bound generation")
	}
	archives, err := filepath.Glob(filepath.Join(old.root, "recovered-active-*", "active.json"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("expected one archived marker, got %v (%v)", archives, err)
	}
	if got, err := os.ReadFile(archives[0]); err != nil || string(got) != string(prior) {
		t.Fatalf("archive lost original marker: %s (%v)", got, err)
	}
	var current struct {
		TaskID string            `json:"task_id"`
		Boot   codexRecoveryBoot `json:"boot"`
	}
	data, err := os.ReadFile(active)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &current); err != nil || current.TaskID != p.TaskID || current.Boot != boot {
		t.Fatalf("new lease did not record current task and boot: %+v (%v)", current, err)
	}
}

func TestCodexConversationHomeAmbiguousMarkerStaysQuarantined(t *testing.T) {
	boot := codexRecoveryBoot{Host: codexStateDigest("machine"), Session: uuid.NewString()}
	for _, tc := range []struct {
		name string
		boot *codexRecoveryBoot
	}{
		{name: "legacy"},
		{name: "same boot", boot: &boot},
		{name: "other host", boot: &codexRecoveryBoot{Host: codexStateDigest("other machine"), Session: uuid.NewString()}},
		{name: "invalid boot", boot: &codexRecoveryBoot{Host: boot.Host, Session: "bad"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			lock, err := lockCodexConversation(root)
			if err != nil {
				t.Fatal(err)
			}
			defer releaseLockFile(lock)
			marker := filepath.Join(root, "active.json")
			before, err := json.Marshal(codexActiveMarker{TaskID: "interrupted", PID: 42, Boot: tc.boot})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(marker, before, 0o600); err != nil {
				t.Fatal(err)
			}
			err = recoverCodexActiveMarker(root, boot)
			if err == nil || !strings.Contains(err.Error(), marker) || !strings.Contains(err.Error(), "move active.json aside") {
				t.Fatalf("expected actionable recovery error for %q, got %v", marker, err)
			}
			if after, err := os.ReadFile(marker); err != nil || string(after) != string(before) {
				t.Fatalf("quarantined marker was changed: %s (%v)", after, err)
			}
		})
	}
}
