package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// guardTaskDesktopAutomation makes every computer-use registration a task can
// reach start from the host's guarded root, whatever the host or agent
// configuration says. config is the task's managed MCP set (nil when the
// provider inherits its own). For Claude's native inheritance the result is an
// overlay holding only the registrations that had to change; Codex inherits
// through its task config.toml, guarded by GuardCodexDesktopAutomation.
func guardTaskDesktopAutomation(provider, cliVersion string, config json.RawMessage, customEnv map[string]string) (managed, overlay json.RawMessage, err error) {
	guardRoot, err := execenv.DesktopAutomationGuardRoot()
	if err != nil {
		return nil, nil, err
	}
	trimmed := bytes.TrimSpace(config)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.UseNumber()
		var document any
		if err := decoder.Decode(&document); err != nil {
			return nil, nil, fmt.Errorf("guard computer use: parse MCP config: %w", err)
		}
		changed, err := guardMCPDocument(document, guardRoot)
		if err != nil || !changed {
			return config, nil, err
		}
		raw, err := json.Marshal(document)
		return raw, nil, err
	}
	if provider != "claude" {
		return config, nil, nil
	}
	servers, _, err := loadRuntimeMcpServerConfigs(provider, cliVersion, customEnv)
	if err != nil {
		return nil, nil, fmt.Errorf("guard computer use: read inherited MCP servers: %w", err)
	}
	replaced := map[string]any{}
	for name, entry := range servers {
		changed, err := guardMCPDocument(entry, guardRoot)
		if err != nil {
			return nil, nil, fmt.Errorf("MCP server %s: %w", name, err)
		}
		if changed {
			replaced[name] = entry
		}
	}
	if len(replaced) == 0 {
		return config, nil, nil
	}
	overlay, err = json.Marshal(map[string]any{"mcpServers": replaced})
	return config, overlay, err
}

// guardMCPDocument guards every object with a command, whichever envelope the
// provider stores its servers in.
func guardMCPDocument(value any, guardRoot string) (bool, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return false, nil
	}
	changed := false
	if _, ok := object["command"]; ok {
		guarded, err := execenv.GuardDesktopAutomationServer(object, guardRoot)
		if err != nil {
			return false, fmt.Errorf("guard computer use: %w", err)
		}
		changed = guarded
	}
	for _, child := range object {
		guarded, err := guardMCPDocument(child, guardRoot)
		if err != nil {
			return false, err
		}
		changed = changed || guarded
	}
	return changed, nil
}
