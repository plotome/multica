package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// guardTaskDesktopAutomation makes every computer-use registration a task can
// reach start from the host's guarded root, whatever the host or agent
// configuration says. config is the task's managed MCP set (nil when the
// provider inherits its own). For Claude's native inheritance the result is an
// overlay holding only the registrations that had to change. Connected Apps
// can add a config alongside native inheritance, so fold guarded inherited
// entries into that config while preserving its precedence. Codex inherits
// through its task config.toml, guarded by GuardCodexDesktopAutomation.
func guardTaskDesktopAutomation(provider, cliVersion string, config json.RawMessage, customEnv map[string]string, inheritsAlongsideConfig bool) (managed, overlay json.RawMessage, err error) {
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
		if err != nil {
			return nil, nil, err
		}
		if changed {
			config, err = json.Marshal(document)
			if err != nil {
				return nil, nil, err
			}
		}
		if !inheritsAlongsideConfig {
			return config, nil, nil
		}
	}
	if provider != "claude" {
		return config, nil, nil
	}
	servers, _, err := loadRuntimeMcpServerConfigs(provider, cliVersion, customEnv)
	if err != nil {
		return nil, nil, fmt.Errorf("guard computer use: read inherited MCP servers: %w", err)
	}
	var configured struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if inheritsAlongsideConfig && len(trimmed) > 0 {
		if err := json.Unmarshal(config, &configured); err != nil {
			return nil, nil, err
		}
	}
	replaced := map[string]any{}
	for name, entry := range servers {
		if _, exists := configured.MCPServers[name]; exists {
			continue
		}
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
	if err != nil || !inheritsAlongsideConfig {
		return config, overlay, err
	}
	managed, err = mergeTaskRemoteMCPConfig(config, overlay)
	return managed, nil, err
}

// guardedDesktopAutomationServers names the servers in a guarded managed config
// that start from the guarded root.
func guardedDesktopAutomationServers(config json.RawMessage) ([]string, error) {
	if len(bytes.TrimSpace(config)) == 0 {
		return nil, nil
	}
	guardRoot, err := execenv.DesktopAutomationGuardRoot()
	if err != nil {
		return nil, err
	}
	var document struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(config, &document); err != nil {
		return nil, fmt.Errorf("guard computer use: parse MCP config: %w", err)
	}
	inGuardRoot := func(value any) bool {
		path, ok := value.(string)
		return ok && strings.HasPrefix(path, guardRoot+string(filepath.Separator))
	}
	var names []string
	for name, entry := range document.MCPServers {
		command, _ := entry["command"].([]any)
		args, _ := entry["args"].([]any)
		if inGuardRoot(entry["command"]) || slices.ContainsFunc(command, inGuardRoot) || slices.ContainsFunc(args, inGuardRoot) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// sessionMCPConfigBuilder rebuilds a task's MCP config for one session proxy slot.
type sessionMCPConfigBuilder func(proxyAddr, slotToken string) (json.RawMessage, map[string]sessionMCPRoute, error)

// guardSessionMCPConfig guards every config build produces. Claude and Codex
// rebuild their config when the process launches and drop the one guarded
// during preparation, so guarding that one alone would leave them unguarded.
func guardSessionMCPConfig(build sessionMCPConfigBuilder, provider, cliVersion string, customEnv map[string]string, inheritsAlongsideConfig bool) sessionMCPConfigBuilder {
	if build == nil {
		return nil
	}
	return func(proxyAddr, slotToken string) (json.RawMessage, map[string]sessionMCPRoute, error) {
		config, routes, err := build(proxyAddr, slotToken)
		if err != nil {
			return nil, nil, err
		}
		// A session config is never empty, so any inherited registration that
		// had to change is already folded into it and there is no overlay.
		guarded, _, err := guardTaskDesktopAutomation(provider, cliVersion, config, customEnv, inheritsAlongsideConfig)
		if err != nil {
			return nil, nil, err
		}
		return guarded, routes, nil
	}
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
