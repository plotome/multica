package daemon

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fixtureLCU = "/fixture/lcu/current/bin/lcu"

// mcpArgs returns the last argument of each server, or its command without args.
func mcpArgs(t *testing.T, raw json.RawMessage) map[string]string {
	t.Helper()
	var document struct {
		McpServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for name, server := range document.McpServers {
		out[name] = strings.Join(append([]string{server.Command}, server.Args...), " ")
	}
	return out
}

func TestDesktopAutomationGuardClaudeInheritance(t *testing.T) {
	home := t.TempDir()
	redirectTestHome(t, home)
	guarded := filepath.Join(home, ".multica", "computer-use-guard", "current", "bin", "lcu")

	// Without host configuration nothing is inherited and nothing is added.
	managed, overlay, err := guardTaskDesktopAutomation("claude", "", nil, nil, false)
	if err != nil || managed != nil || overlay != nil {
		t.Fatalf("empty host: %s %s %v", managed, overlay, err)
	}

	config := `{"mcpServers":{"lcu":{"command":"node","args":["/fixture/claude.mjs","` + fixtureLCU + `","--chrome"],"env":{"KEEP":"1"}},"other":{"command":"other"}}}`
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	// No guard is installed here: the rewrite must not depend on it, so the launch fails closed.
	for _, inherited := range []string{"", "null"} {
		managed, overlay, err = guardTaskDesktopAutomation("claude", "", json.RawMessage(inherited), nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if string(managed) != inherited {
			t.Fatalf("native inheritance became managed: %s", managed)
		}
		if got := mcpArgs(t, overlay); len(got) != 1 || got["lcu"] != "node /fixture/claude.mjs "+guarded+" --chrome" {
			t.Fatalf("overlay = %v", got)
		}
		if !strings.Contains(string(overlay), `"KEEP":"1"`) {
			t.Fatalf("overlay dropped environment: %s", overlay)
		}
	}

	apps := json.RawMessage(`{"mcpServers":{"apps":{"command":"fixture-apps"}}}`)
	managed, overlay, err = guardTaskDesktopAutomation("claude", "", apps, nil, true)
	if err != nil || overlay != nil {
		t.Fatalf("additive Apps: overlay=%s err=%v", overlay, err)
	}
	if got := mcpArgs(t, managed); len(got) != 2 || got["apps"] != "fixture-apps" ||
		got["lcu"] != "node /fixture/claude.mjs "+guarded+" --chrome" {
		t.Fatalf("guarded Apps config = %v", got)
	}

	// An already guarded registration needs no overlay.
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte(strings.ReplaceAll(config, fixtureLCU, guarded)), 0o600)
	if _, overlay, err = guardTaskDesktopAutomation("claude", "", nil, nil, false); err != nil || overlay != nil {
		t.Fatalf("guarded host: %s %v", overlay, err)
	}
	// An unreadable host configuration is not assumed to be safe.
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte("{"), 0o600)
	if _, _, err = guardTaskDesktopAutomation("claude", "", nil, nil, false); err == nil {
		t.Fatal("malformed host configuration accepted")
	}
}

func TestDesktopAutomationGuardManagedConfig(t *testing.T) {
	home := t.TempDir()
	redirectTestHome(t, home)
	root := filepath.Join(home, ".multica", "computer-use-guard", "current")

	// The agent's own entry wins a same-name merge, so it must be guarded too.
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"lcu":{"command":"`+fixtureLCU+`"}}}`), 0o600)
	merged, err := mergeRuntimeAndAgentMcpConfig("claude", "", json.RawMessage(`{"mcpServers":{"lcu":{"command":"/agent/bin/lcu","args":["--chrome"]},"renamed":{"command":"node","args":["/x/lcu/runtime.mjs"]},"path":{"command":"lcu"},"plain":{"command":"notes","args":["/bin/lcubar"]}}}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"claude", "codex", "opencode"} {
		managed, overlay, err := guardTaskDesktopAutomation(provider, "", merged, nil, false)
		if err != nil || overlay != nil {
			t.Fatalf("%s: overlay=%s err=%v", provider, overlay, err)
		}
		got := mcpArgs(t, managed)
		want := map[string]string{
			"lcu":     filepath.Join(root, "bin/lcu") + " --chrome",
			"renamed": "node " + filepath.Join(root, "lcu/runtime.mjs"),
			"path":    filepath.Join(root, "bin/lcu"),
			"plain":   "notes /bin/lcubar",
		}
		for name, value := range want {
			if got[name] != value {
				t.Errorf("%s %s = %q, want %q", provider, name, got[name], value)
			}
		}
	}

	// Antigravity refuses a run whose own entry would replace one of these.
	managed, _, err := guardTaskDesktopAutomation("antigravity", "", merged, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if names, err := guardedDesktopAutomationServers(managed); err != nil || !slices.Equal(names, []string{"lcu", "path", "renamed"}) {
		t.Fatalf("guarded servers = %v, %v", names, err)
	}

	// Unrelated configuration passes through byte for byte.
	plain := json.RawMessage(`{ "mcpServers": {"a":{"command":"a","timeout":12345678901234567}} }`)
	if managed, _, err := guardTaskDesktopAutomation("codex", "", plain, nil, false); err != nil || string(managed) != string(plain) {
		t.Fatalf("unrelated config changed: %s %v", managed, err)
	}
	// A launcher hidden inside a shell command is refused, not passed on.
	if _, _, err := guardTaskDesktopAutomation("codex", "", json.RawMessage(`{"mcpServers":{"x":{"command":"sh","args":["-c","exec /x/bin/lcu --chrome"]}}}`), nil, false); err == nil {
		t.Fatal("wrapped launcher accepted")
	}
}

func TestDesktopAutomationGuardCodexTaskHome(t *testing.T) {
	home := t.TempDir()
	redirectTestHome(t, home)
	guarded := filepath.Join(home, ".multica", "computer-use-guard", "current", "bin", "lcu")
	codexHome := t.TempDir()
	path := filepath.Join(codexHome, "config.toml")
	before := "[mcp_servers.other]\ncommand = 'other'\n[mcp_servers.lcu]\ncommand = 'node'\nargs = ['/fixture/codex.mjs', '" + fixtureLCU + "', '--chrome']\nenabled_tools = ['js']\n[mcp_servers.lcu.tools.js]\noutput_token_limit = 25000\n[[hooks.Stop]]\nhooks = [{type='mcp_tool', server='lcu', tool='turn_ended'}]\n"
	os.WriteFile(path, []byte(before), 0o600)
	// No host Codex runtime config: the guard must not depend on it.
	for range 2 {
		if err := configureCodexTaskShellEnvironment("codex", codexHome, nil, nil, nil, nil, slog.Default()); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := os.ReadFile(path)
	if strings.Contains(string(after), fixtureLCU) || strings.Count(string(after), guarded) != 1 {
		t.Fatalf("launcher not guarded:\n%s", after)
	}
	for _, keep := range []string{"'other'", "output_token_limit", "turn_ended", "--chrome", "enabled_tools"} {
		if !strings.Contains(string(after), keep) {
			t.Fatalf("config lost %s:\n%s", keep, after)
		}
	}
	// A registration that cannot be rewritten safely fails the task.
	os.WriteFile(path, []byte("mcp_servers = { lcu = { command = '"+fixtureLCU+"' } }\n"), 0o600)
	if err := configureCodexTaskShellEnvironment("codex", codexHome, nil, nil, nil, nil, slog.Default()); err == nil {
		t.Fatal("inline registration launched unguarded")
	}
}

// Claude and Codex launch with the config rebuilt for their proxy slot, not the
// one guarded during preparation, so every rebuild must be guarded as well.
func TestDesktopAutomationGuardSessionMCPConfig(t *testing.T) {
	home := t.TempDir()
	redirectTestHome(t, home)
	guarded := filepath.Join(home, ".multica", "computer-use-guard", "current", "bin", "lcu")
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"inherited":{"command":"`+fixtureLCU+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	build := func(proxyAddr, slotToken string) (json.RawMessage, map[string]sessionMCPRoute, error) {
		config := `{"mcpServers":{"lcu":{"command":"` + fixtureLCU + `"},"proxy":{"command":"` + proxyAddr + `","args":["` + slotToken + `"]}}}`
		return json.RawMessage(config), map[string]sessionMCPRoute{"route": {serverName: "proxy"}}, nil
	}
	for _, tc := range []struct {
		provider  string
		inherits  bool
		inherited string
	}{
		{provider: "claude"},
		{provider: "claude", inherits: true, inherited: guarded},
		{provider: "codex"},
	} {
		// Each slot gets its own config: a retry must be guarded like the first launch.
		for _, slot := range []string{"first", "retry"} {
			config, routes, err := guardSessionMCPConfig(build, tc.provider, "", nil, tc.inherits)("addr", slot)
			if err != nil {
				t.Fatal(err)
			}
			got := mcpArgs(t, config)
			if got["lcu"] != guarded || got["inherited"] != tc.inherited || got["proxy"] != "addr "+slot {
				t.Errorf("%s inherits=%v slot %s = %v", tc.provider, tc.inherits, slot, got)
			}
			if routes["route"].serverName != "proxy" {
				t.Errorf("%s dropped the slot routes: %v", tc.provider, routes)
			}
		}
	}
	if guardSessionMCPConfig(nil, "claude", "", nil, false) != nil {
		t.Error("a task without session MCP gained a builder")
	}
	wrapped := func(string, string) (json.RawMessage, map[string]sessionMCPRoute, error) {
		return json.RawMessage(`{"mcpServers":{"x":{"command":"sh","args":["-c","exec /x/bin/lcu --chrome"]}}}`), nil, nil
	}
	if _, _, err := guardSessionMCPConfig(wrapped, "codex", "", nil, false)("addr", "slot"); err == nil {
		t.Error("wrapped launcher accepted at launch")
	}
}
