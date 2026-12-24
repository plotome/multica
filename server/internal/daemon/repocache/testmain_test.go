package repocache

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain turns off Git's automatic maintenance for the whole package. Commits
// and fetches fork a detached `git maintenance run --auto`, which repacks a
// repository while a test is cloning it by path or removing its directory.
func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "repocache-gitconfig-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		config := filepath.Join(dir, "gitconfig")
		if err := os.WriteFile(config, []byte("[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := os.Setenv("GIT_CONFIG_GLOBAL", config); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return m.Run()
	}())
}
