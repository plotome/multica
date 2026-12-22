package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDiscoveryCacheKeyScopesByExecutable pins the key shape: an empty path
// keeps the bare provider key (what a built-in on PATH resolves to), and two
// executables of the same protocol family never collapse onto one key.
func TestDiscoveryCacheKeyScopesByExecutable(t *testing.T) {
	if got, want := discoveryCacheKey("hermes", Command{}), "hermes"; got != want {
		t.Fatalf("discoveryCacheKey(hermes, \"\") = %q, want %q", got, want)
	}
	builtin := discoveryCacheKey("hermes", Command{Path: "/usr/local/bin/hermes"})
	custom := discoveryCacheKey("hermes", Command{Path: "/usr/local/bin/jcode"})
	if builtin == custom {
		t.Fatalf("same key %q for two different executables", builtin)
	}
	if builtin == "hermes" || custom == "hermes" {
		t.Fatalf("a path-scoped key must differ from the bare provider key: %q / %q", builtin, custom)
	}
}

// TestCachedDiscoveryDoesNotShareMemoAcrossExecutables is the reason the key
// carries the path (MUL-5789). A host can run a built-in runtime and a custom
// runtime profile of the same protocol family at once — the reporter's own
// `MULTICA_HERMES_PATH` workaround produces exactly that pair. With a
// provider-only key the first discovery to land would answer for both for the
// full TTL, reintroducing the catalog/binary mismatch the daemon-side fix
// removes.
func TestCachedDiscoveryDoesNotShareMemoAcrossExecutables(t *testing.T) {
	builtinKey := discoveryCacheKey("hermes", Command{Path: "/usr/local/bin/hermes"})
	customKey := discoveryCacheKey("hermes", Command{Path: "/usr/local/bin/jcode"})
	reset := func() {
		modelCacheMu.Lock()
		delete(modelCache, builtinKey)
		delete(modelCache, customKey)
		modelCacheMu.Unlock()
	}
	reset()
	t.Cleanup(reset)

	discover := func(id string, calls *int) func() (Catalog, error) {
		return func() (Catalog, error) {
			*calls++
			return Catalog{Models: []Model{{ID: id}}}, nil
		}
	}

	var builtinCalls, customCalls int
	if _, err := cachedDiscovery(builtinKey, discover("hermes-model", &builtinCalls)); err != nil {
		t.Fatalf("cachedDiscovery(builtin): %v", err)
	}

	got, err := cachedDiscovery(customKey, discover("jcode-model", &customCalls))
	if err != nil {
		t.Fatalf("cachedDiscovery(custom): %v", err)
	}
	if customCalls != 1 {
		t.Fatalf("custom executable must run its own discovery, got %d calls", customCalls)
	}
	if len(got.Models) != 1 || got.Models[0].ID != "jcode-model" {
		t.Fatalf("custom key served the built-in catalog: %+v", got.Models)
	}

	// The built-in entry is still memoized under its own key.
	if _, err := cachedDiscovery(builtinKey, discover("hermes-model", &builtinCalls)); err != nil {
		t.Fatalf("cachedDiscovery(builtin, second): %v", err)
	}
	if builtinCalls != 1 {
		t.Fatalf("built-in discovery should have been served from cache, got %d calls", builtinCalls)
	}
}

// A catalog must not outlive the binary it was read from: after an upgrade
// behind an unchanged path, the old one would reject models only the new
// release supports.
func TestDiscoveryCacheKeyChangesWithTheInstalledRelease(t *testing.T) {
	dir := t.TempDir()
	// Same size throughout, so only the modification time tells releases apart.
	installed := time.Unix(1_700_000_000, 0)
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		installed = installed.Add(time.Minute)
		if err := os.Chtimes(path, installed, installed); err != nil {
			t.Fatal(err)
		}
		return path
	}

	overwritten := write("claude", "v1")
	before := discoveryCacheKey("claude", Command{Path: overwritten})
	if again := discoveryCacheKey("claude", Command{Path: overwritten}); again != before {
		t.Fatalf("key is not stable for an unchanged binary: %q / %q", before, again)
	}
	write("claude", "v2")
	if after := discoveryCacheKey("claude", Command{Path: overwritten}); after == before {
		t.Fatalf("in-place overwrite kept the key %q", before)
	}

	v1, v2 := write("claude-1", "v1"), write("claude-2", "v2")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(v1, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	before = discoveryCacheKey("claude", Command{Path: link})
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(v2, link); err != nil {
		t.Fatal(err)
	}
	if after := discoveryCacheKey("claude", Command{Path: link}); after == before {
		t.Fatalf("repointed link kept the key %q", before)
	}
}
