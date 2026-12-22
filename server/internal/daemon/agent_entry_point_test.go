package daemon

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// discoverVersionedCodex installs version under root, points PATH at the
// stable bin directory, and returns the entry real discovery produces for it.
func discoverVersionedCodex(t *testing.T, root, version string) (AgentEntry, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlink/exec-bit layout is POSIX-specific")
	}
	stubDetectVersionFromPath(t)
	stableBin := filepath.Join(root, "bin")
	pinned := installVersionedCodex(t, root, version, stableBin)
	t.Setenv("PATH", stableBin)
	// Keep the login-shell fallback away from CLIs installed on the host.
	t.Setenv("SHELL", filepath.Join(t.TempDir(), "fish"))
	t.Setenv("MULTICA_CODEX_PATH", "")

	entry, ok := probeAgentCLIs()["codex"]
	if !ok || entry.Path != pinned {
		t.Fatalf("discovered entry = %+v (found %v), want path %q", entry, ok, pinned)
	}
	return entry, stableBin
}

// An installer that keeps earlier releases upgrades by repointing the entry
// point. The pinned file never vanishes, so the vanished-path self-heal alone
// would launch the old release until the daemon restarts.
func TestFollowEntryPoint_AdoptsReleaseInstalledBesideTheOldOne(t *testing.T) {
	root := t.TempDir()
	entry, stableBin := discoverVersionedCodex(t, root, "0.144.1")
	d := newSelfHealTestDaemon()
	d.setAgentVersion("codex", "0.144.1")
	ctx := context.Background()

	if got, ver := d.resolveAgentEntry(ctx, "codex", entry); got.Path != entry.Path || ver != "0.144.1" {
		t.Fatalf("before upgrade: got (%q, %q)", got.Path, ver)
	}

	v2 := installVersionedCodex(t, root, "0.144.3", stableBin)
	if !agentExecutablePresent(entry.Path) {
		t.Fatal("the old release must still be installed for this test to mean anything")
	}
	got, ver, err := d.resolveAgentEntryForLaunch(ctx, "codex", entry)
	if err != nil || got.Path != v2 || ver != "0.144.3" {
		t.Fatalf("after upgrade: got (%q, %q, %v), want (%q, 0.144.3)", got.Path, ver, err, v2)
	}
	if v := d.agentVersion("codex"); v != "0.144.3" {
		t.Fatalf("registration version = %q, want 0.144.3", v)
	}

	// A second upgrade and a rollback are followed from the healed state too.
	v3 := installVersionedCodex(t, root, "0.144.5", stableBin)
	if got, ver := d.resolveAgentEntry(ctx, "codex", entry); got.Path != v3 || ver != "0.144.5" {
		t.Fatalf("second upgrade: got (%q, %q), want (%q, 0.144.5)", got.Path, ver, v3)
	}
	v1 := installVersionedCodex(t, root, "0.144.1", stableBin)
	if got, ver := d.resolveAgentEntry(ctx, "codex", entry); got.Path != v1 || ver != "0.144.1" {
		t.Fatalf("rollback: got (%q, %q), want (%q, 0.144.1)", got.Path, ver, v1)
	}
}

// The release in use still works, so an unusable new target must neither be
// launched nor reported as a verdict that takes the runtime offline.
func TestFollowEntryPoint_KeepsWorkingReleaseWhenNewTargetIsUnusable(t *testing.T) {
	for name, breakEntryPoint := range map[string]func(t *testing.T, root, stableBin string){
		"below minimum version": func(t *testing.T, root, stableBin string) {
			installVersionedCodex(t, root, "0.9.0", stableBin)
		},
		"unreadable version": func(t *testing.T, root, stableBin string) {
			installVersionedCodex(t, root, "garbage", stableBin)
		},
		"dangling link": func(t *testing.T, root, stableBin string) {
			target := installVersionedCodex(t, root, "0.144.3", stableBin)
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
		},
		"link removed": func(t *testing.T, _, stableBin string) {
			if err := os.Remove(filepath.Join(stableBin, "codex")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			entry, stableBin := discoverVersionedCodex(t, root, "0.144.1")
			d := newSelfHealTestDaemon()
			d.setAgentVersion("codex", "0.144.1")

			breakEntryPoint(t, root, stableBin)
			got, ver, outcome := d.resolveAgentEntryWithHeal(context.Background(), "codex", entry)
			if got.Path != entry.Path || ver != "0.144.1" {
				t.Fatalf("got (%q, %q), want the release in use (%q, 0.144.1)", got.Path, ver, entry.Path)
			}
			if outcome.rejected != nil || outcome.failure != nil {
				t.Fatalf("outcome = %+v, want no verdict against a working runtime", outcome)
			}
		})
	}
}

// Falling back to the release pinned at startup must not report the version of
// the vanished one: launch policy such as the Codex sandbox is keyed off it.
func TestFollowEntryPoint_PairsVersionWhenAdoptedReleaseVanishes(t *testing.T) {
	for name, relink := range map[string]bool{"link restored": true, "link dangling": false} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			entry, stableBin := discoverVersionedCodex(t, root, "0.144.1")
			d := newSelfHealTestDaemon()
			d.setAgentVersion("codex", "0.144.1")
			ctx := context.Background()

			v2 := installVersionedCodex(t, root, "0.144.3", stableBin)
			if got, _ := d.resolveAgentEntry(ctx, "codex", entry); got.Path != v2 {
				t.Fatalf("upgrade not adopted: %q", got.Path)
			}
			if err := os.Remove(v2); err != nil {
				t.Fatal(err)
			}
			if relink {
				installVersionedCodex(t, root, "0.144.1", stableBin)
			}
			if got, ver := d.resolveAgentEntry(ctx, "codex", entry); got.Path != entry.Path || ver != "0.144.1" {
				t.Fatalf("got (%q, %q), want (%q, 0.144.1)", got.Path, ver, entry.Path)
			}
		})
	}
}

// Following the entry point must not turn into following PATH.
func TestFollowEntryPoint_IgnoresAnotherInstallEarlierOnPath(t *testing.T) {
	root := t.TempDir()
	entry, stableBin := discoverVersionedCodex(t, root, "0.144.1")
	d := newSelfHealTestDaemon()
	d.setAgentVersion("codex", "0.144.1")

	other := filepath.Join(t.TempDir(), "bin")
	installVersionedCodex(t, t.TempDir(), "0.150.0", other)
	t.Setenv("PATH", other+string(os.PathListSeparator)+stableBin)

	if got, ver := d.resolveAgentEntry(context.Background(), "codex", entry); got.Path != entry.Path || ver != "0.144.1" {
		t.Fatalf("PATH change redirected the launch: got (%q, %q), want (%q, 0.144.1)", got.Path, ver, entry.Path)
	}

	// Nor when the upgrade deletes the old release: the link still decides.
	if err := os.Remove(entry.Path); err != nil {
		t.Fatal(err)
	}
	v2 := installVersionedCodex(t, root, "0.144.3", stableBin)
	if got, ver := d.resolveAgentEntry(context.Background(), "codex", entry); got.Path != v2 || ver != "0.144.3" {
		t.Fatalf("after the old release was deleted: got (%q, %q), want (%q, 0.144.3)", got.Path, ver, v2)
	}
}

func TestResolveAgentExecutable_NameDispatchingShimHasNoSeparateEntryPoint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink/exec-bit layout is POSIX-specific")
	}
	bin := t.TempDir()
	shim := filepath.Join(t.TempDir(), "volta-shim")
	writeExecStub(t, shim)
	if err := os.Symlink(shim, filepath.Join(bin, "codex")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if path, entryPoint, err := resolveAgentExecutable("codex"); err != nil || entryPoint != "" || filepath.Base(path) != "codex" {
		t.Fatalf("got (%q, %q, %v), want the invoked name with no entry point", path, entryPoint, err)
	}
}
