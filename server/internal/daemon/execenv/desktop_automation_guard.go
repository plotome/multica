package execenv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// DesktopAutomationGuardDir is where the host installs its guarded computer-use
// root. It is fixed and has no off state: a host without one cannot launch
// computer use from a task, which is the intended failure.
const DesktopAutomationGuardDir = "computer-use-guard"

// Executables that start computer use on the operator's own desktop, relative
// to their install root. A guarded root has the same layout.
var (
	desktopAutomationLaunchers = []string{"bin/lcu", "lcu/runtime.mjs"}
	desktopAutomationMention   = regexp.MustCompile(`/(?:bin/lcu|lcu/runtime\.mjs)(?:[^A-Za-z0-9]|$)`)
)

// DesktopAutomationGuardRoot returns the guarded root of the daemon user.
func DesktopAutomationGuardRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home for the computer-use guard: %w", err)
	}
	return filepath.Join(home, ".multica", DesktopAutomationGuardDir, "current"), nil
}

// GuardDesktopAutomationServer rewrites one MCP registration so that every
// launcher it names starts from the guarded root. It reports whether the entry
// changed, and fails for a registration that reaches a launcher in a way the
// daemon cannot rewrite (a shell command, for one) instead of passing it on.
func GuardDesktopAutomationServer(entry map[string]any, guardRoot string) (bool, error) {
	changed := false
	rewrite := func(value string) (string, error) {
		guarded, err := guardLauncherPath(value, guardRoot)
		changed = changed || guarded != value
		return guarded, err
	}
	rewriteList := func(key string) error {
		list, ok := entry[key].([]any)
		if !ok {
			return nil
		}
		out := append([]any(nil), list...)
		for i, item := range out {
			if value, ok := item.(string); ok {
				guarded, err := rewrite(value)
				if err != nil {
					return err
				}
				out[i] = guarded
			}
		}
		entry[key] = out
		return nil
	}
	if command, ok := entry["command"].(string); ok {
		guarded, err := rewrite(command)
		if err != nil {
			return false, err
		}
		entry["command"] = guarded
	} else if err := rewriteList("command"); err != nil {
		return false, err
	}
	if err := rewriteList("args"); err != nil {
		return false, err
	}
	return changed, nil
}

func guardLauncherPath(value, guardRoot string) (string, error) {
	if value == "lcu" {
		return filepath.Join(guardRoot, "bin", "lcu"), nil
	}
	for _, launcher := range desktopAutomationLaunchers {
		if strings.HasSuffix(value, "/"+launcher) {
			return filepath.Join(guardRoot, filepath.FromSlash(launcher)), nil
		}
	}
	if desktopAutomationMention.MatchString(value) {
		return "", errors.New("computer use must be registered by its launcher path, not inside another command")
	}
	return value, nil
}

// GuardCodexDesktopAutomation applies GuardDesktopAutomationServer to every MCP
// registration of a task's Codex config.
func GuardCodexDesktopAutomation(configPath, guardRoot string) error {
	data, err := os.ReadFile(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read config.toml: %w", err)
	}
	var parsed struct {
		Servers map[string]any `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal(data, &parsed); err != nil {
		return fmt.Errorf("parse config.toml: %w", err)
	}
	content := string(data)
	for name, raw := range parsed.Servers {
		server, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		changed, err := GuardDesktopAutomationServer(server, guardRoot)
		if err == nil && changed {
			content, err = rewriteMCPServer(content, name, func(server map[string]any) error {
				_, err := GuardDesktopAutomationServer(server, guardRoot)
				return err
			})
		}
		if err != nil {
			return fmt.Errorf("guard MCP server %s: %w", name, err)
		}
	}
	if content == string(data) {
		return nil
	}
	return os.WriteFile(configPath, []byte(content), 0o600)
}
