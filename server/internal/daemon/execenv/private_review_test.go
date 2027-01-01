package execenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivateReviewCodexHome(t *testing.T) {
	shared := t.TempDir()
	t.Setenv("CODEX_HOME", shared)
	t.Setenv(MulticaCodexMultiAgentEnv, "")
	original := `[features]
multi_agent = false
multi_agent_v2 = { enabled = false, keep = true }
[agents]
enabled = false
max_threads = 5
`
	source := filepath.Join(shared, "config.toml")
	if err := os.WriteFile(source, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	task := TaskContextForEnv{PrivateReview: true, PrivateReviewOnly: true, AgentID: "agent", ChatSessionID: "chat"}
	if brief := buildMetaSkillContent("codex", task); !strings.Contains(brief, "MULTICA_PRIVATE_SILENT") || strings.Contains(brief, "multica attachment upload <local-path>") {
		t.Fatal("silent task received delivery instructions")
	}
	params := conversationHomeParams()
	params.Task = task
	lease, err := ClaimCodexConversationHome(params)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	root := t.TempDir()
	env, err := Prepare(PrepareParams{
		WorkspacesRoot: root, WorkspaceID: params.WorkspaceID, TaskID: "11111111-1111-1111-1111-111111111111",
		Provider: "codex", CodexVersion: "0.145.0", AgentName: "Reviewer", CodexConversationHome: lease.Home(), Task: task,
	}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer env.Cleanup(true)
	check := func(enabled bool) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(lease.Home(), "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		config := parseTOML(t, string(data))
		if !enabled {
			requireMultiAgentDisabled(t, config)
			return
		}
		agents := config["agents"].(map[string]any)
		features := config["features"].(map[string]any)
		v2 := features["multi_agent_v2"].(map[string]any)
		if agents["enabled"] != true || agents["max_threads"] != int64(5) || features["multi_agent"] != nil || v2["enabled"] != nil || v2["keep"] != true {
			t.Fatalf("stale Codex state: %#v", config)
		}
	}
	check(true)
	for _, enabled := range []bool{false, true} {
		task.PrivateReview = enabled
		task.PrivateReviewOnly = false
		reused := Reuse(ReuseParams{WorkDir: env.WorkDir, Provider: "codex", CodexVersion: "0.145.0", CodexConversationHome: lease.Home(), Task: task}, testLogger())
		if reused == nil || reused.CodexHome != lease.Home() {
			t.Fatal("leased home not reused")
		}
		check(enabled)
	}
	if err := lease.StartFreshGeneration(); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareFreshCodexConversationHome(lease.Home(), CodexHomeOptions{CodexVersion: "0.145.0"}, task, testLogger(), nil); err != nil {
		t.Fatal(err)
	}
	check(true)
	if data, err := os.ReadFile(source); err != nil || string(data) != original {
		t.Fatal("shared config changed")
	}
}

func TestPrivateReviewCodexConfig(t *testing.T) {
	t.Setenv(MulticaCodexMultiAgentEnv, "")
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, version := range []string{"0.145.0", "0.144.0", ""} {
		if err := applyCodexMultiAgentPolicy(path, version, true, testLogger()); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		parsed := parseTOML(t, string(data))
		if version == "0.145.0" {
			if parsed["agents"].(map[string]any)["enabled"] != true {
				t.Fatal("modern review not enabled")
			}
		} else if parsed["agents"] != nil || parsed["features"].(map[string]any)["multi_agent"] != true {
			t.Fatal("legacy review not enabled")
		}
		if err := ensureCodexMultiAgentConfig(path, "0.145.0", testLogger()); err != nil {
			t.Fatal(err)
		}
		ordinary, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		requireMultiAgentDisabled(t, parseTOML(t, string(ordinary)))
	}
}
