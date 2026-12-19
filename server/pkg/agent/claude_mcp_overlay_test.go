package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// An overlay must reach Claude without strict mode, which would drop the
// user's other inherited servers; a managed set keeps replacing everything.
func TestClaudeMcpOverlayKeepsNativeInheritance(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}
	overlay := json.RawMessage(`{"mcpServers":{"cu":{"command":"guarded"}}}`)
	managed := json.RawMessage(`{"mcpServers":{"only":{"command":"managed"}}}`)
	for _, tc := range []struct {
		name       string
		opts       ExecOptions
		wantConfig string
		wantStrict bool
	}{
		{"inherit", ExecOptions{}, "", false},
		{"overlay", ExecOptions{McpOverlay: overlay}, "guarded", false},
		{"managed", ExecOptions{McpConfig: managed, McpOverlay: overlay}, "managed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			fake, record := filepath.Join(dir, "claude"), filepath.Join(dir, "record")
			writeTestExecutable(t, fake, []byte("#!/bin/sh\nIFS= read -r _\nfor a in \"$@\"; do echo \"$a\"; case $p in --mcp-config) cat \"$a\";; esac; p=$a; done > '"+record+"'\nexit 3\n"))
			backend, err := New("claude", Config{ExecutablePath: fake, Env: map[string]string{"IS_SANDBOX": "1"}, Logger: slog.Default()})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			tc.opts.Timeout = 5 * time.Second
			session, err := backend.Execute(ctx, "prompt", tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				for range session.Messages {
				}
			}()
			<-session.Result
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			if strings.Contains(got, "--mcp-config") != (tc.wantConfig != "") || !strings.Contains(got, tc.wantConfig) {
				t.Fatalf("mcp config: %s", got)
			}
			if strings.Contains(got, "--strict-mcp-config") != tc.wantStrict {
				t.Fatalf("strict mode: %s", got)
			}
		})
	}
	b := &claudeBackend{cfg: Config{Logger: slog.Default()}}
	if b.warmFingerprint("claude", ExecOptions{}) == b.warmFingerprint("claude", ExecOptions{McpOverlay: overlay}) {
		t.Fatal("a warm process started without the overlay would be reused")
	}
}
