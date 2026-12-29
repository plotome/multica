package execenv

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// NestedRepositoriesDir is where nested repositories moved out of the checkout
// of this entry are kept. It sits beside the entry, on the same filesystem, and
// outlives it: GC skips hidden directories.
func NestedRepositoriesDir(entryRoot string) string {
	return filepath.Join(filepath.Dir(entryRoot), ".nested-repos", filepath.Base(entryRoot))
}

// setAsideNestedRepositories moves every nested repository that is neither
// ignored nor a registered submodule out of a persistent checkout. A branch can
// hold only such a repository's gitlink, so `git clean` skips it, the checkout
// never gets clean again and every later turn fails to start. Its commits and
// edits exist nowhere else, so it is moved rather than removed.
func setAsideNestedRepositories(checkout, entryRoot string, logger *slog.Logger) error {
	gitDir, err := runGitTrimmed(checkout, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	s := nestedRepositories{checkout: checkout, gitDir: gitDir}
	if err := s.find(checkout); err != nil || len(s.found) == 0 {
		return err
	}
	// Every .git file is resolved and dealt with before anything moves: one
	// nested repository can point into another.
	if err := s.detachGitDirs(); err != nil {
		return err
	}
	return s.move(NestedRepositoriesDir(entryRoot), logger)
}

type nestedRepositories struct {
	checkout string
	gitDir   string
	found    []nestedRepository
}

type nestedRepository struct {
	dir string
	// Set for a tracked or staged gitlink: the repository holding it and the
	// path there.
	parent, gitlink string
	// linked marks a worktree of a repository outside the checkout.
	linked bool
}

// find collects the nested repositories of repo, which is the checkout or one
// of its submodules.
func (s *nestedRepositories) find(repo string) error {
	modules, err := localSubmodules(repo)
	if err != nil {
		return err
	}
	registered := make(map[string]bool, len(modules))
	for _, module := range modules {
		registered[module.path] = true
		dir := filepath.Join(repo, filepath.FromSlash(module.path))
		if initialized, err := hasGitEntry(dir); err != nil {
			return err
		} else if initialized {
			if err := s.find(dir); err != nil {
				return fmt.Errorf("submodule %q: %w", module.path, err)
			}
		}
	}

	// Git lists an untracked repository as its directory, with a slash.
	untracked, err := runGitStdout(repo, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return err
	}
	for _, name := range strings.Split(untracked, "\x00") {
		if path, ok := strings.CutSuffix(name, "/"); ok {
			s.found = append(s.found, nestedRepository{dir: filepath.Join(repo, filepath.FromSlash(path))})
		}
	}

	index, err := runGitStdout(repo, "ls-files", "-z", "--stage")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(index, "\x00") {
		header, path, _ := strings.Cut(entry, "\t")
		if !strings.HasPrefix(header, "160000 ") || registered[path] {
			continue
		}
		dir := filepath.Join(repo, filepath.FromSlash(path))
		if initialized, err := hasGitEntry(dir); err != nil {
			return err
		} else if initialized {
			s.found = append(s.found, nestedRepository{dir: dir, parent: repo, gitlink: path})
		}
	}
	return nil
}

// detachGitDirs gives a repository whose Git directory lives elsewhere in the
// checkout, or in the checkout's own Git directory, a .git directory of its
// own, so that the saved copy does not depend on anything left behind.
func (s *nestedRepositories) detachGitDirs() error {
	type detach struct {
		index          int
		gitDir, common string
	}
	var linked, standalone []detach
	for i, nested := range s.found {
		dotGit, err := os.Lstat(filepath.Join(nested.dir, ".git"))
		if err != nil {
			return fmt.Errorf("inspect nested repository %s: %w", nested.dir, err)
		}
		if !dotGit.Mode().IsRegular() {
			continue
		}
		out, err := runGitTrimmed(nested.dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
		if err != nil {
			return fmt.Errorf("resolve nested repository %s: %w", nested.dir, err)
		}
		gitDir, common, ok := strings.Cut(out, "\n")
		if !ok {
			return fmt.Errorf("resolve nested repository %s: unexpected rev-parse output %q", nested.dir, out)
		}
		d := detach{index: i, gitDir: gitDir, common: common}
		switch {
		case !withinModuleRoot(s.checkout, common) && !withinModuleRoot(s.gitDir, common):
			s.found[i].linked = gitDir != common
		case gitDir != common:
			linked = append(linked, d)
		default:
			standalone = append(standalone, d)
		}
	}
	// Worktrees copy the repository they share, so they go before the ones
	// that take theirs away.
	for _, d := range linked {
		dotGit := filepath.Join(s.found[d.index].dir, ".git")
		if err := os.Remove(dotGit); err != nil {
			return err
		}
		if err := os.CopyFS(dotGit, os.DirFS(d.common)); err != nil {
			return fmt.Errorf("copy the Git directory of %s: %w", s.found[d.index].dir, err)
		}
		if err := os.RemoveAll(filepath.Join(dotGit, "worktrees")); err != nil {
			return err
		}
		// The worktree's own HEAD and index replace the shared ones.
		for _, name := range []string{"HEAD", "index"} {
			data, err := os.ReadFile(filepath.Join(d.gitDir, name))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dotGit, name), data, 0o644); err != nil {
				return err
			}
		}
		if err := s.settleGitDir(dotGit); err != nil {
			return err
		}
	}
	for _, d := range standalone {
		dotGit := filepath.Join(s.found[d.index].dir, ".git")
		if err := os.Remove(dotGit); err != nil {
			return err
		}
		if err := os.Rename(d.gitDir, dotGit); err != nil {
			return fmt.Errorf("take over the Git directory of %s: %w", s.found[d.index].dir, err)
		}
		if err := s.settleGitDir(dotGit); err != nil {
			return err
		}
	}
	return nil
}

// settleGitDir makes a relocated Git directory serve the directory around it.
func (s *nestedRepositories) settleGitDir(gitDir string) error {
	config := filepath.Join(gitDir, "config")
	if out, err := runGit(s.checkout, "config", "--file", config, "--unset-all", "core.worktree"); err != nil {
		var exit *exec.ExitError
		// Exit 5: there was nothing to unset.
		if !errors.As(err, &exit) || exit.ExitCode() != 5 {
			return fmt.Errorf("configure %s: %s: %w", gitDir, strings.TrimSpace(out), err)
		}
	}
	if out, err := runGit(s.checkout, "config", "--file", config, "core.bare", "false"); err != nil {
		return fmt.Errorf("configure %s: %s: %w", gitDir, strings.TrimSpace(out), err)
	}
	return nil
}

func (s *nestedRepositories) move(holding string, logger *slog.Logger) error {
	if err := os.MkdirAll(holding, 0o700); err != nil {
		return err
	}
	batch, err := os.MkdirTemp(holding, time.Now().UTC().Format("20060102T150405Z-"))
	if err != nil {
		return err
	}
	for _, nested := range s.found {
		rel, err := filepath.Rel(s.checkout, nested.dir)
		if err != nil {
			return err
		}
		dest := filepath.Join(batch, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		if err := os.Rename(nested.dir, dest); err != nil {
			return fmt.Errorf("set aside nested repository %s: %w", rel, err)
		}
		if logger != nil {
			logger.Warn("execenv: moved a nested repository out of the persistent checkout", "path", rel, "saved_to", dest)
		}
		if nested.linked {
			// Point its repository at the new place, or the next prune drops
			// the registration.
			if out, err := runGit(dest, "worktree", "repair"); err != nil && logger != nil {
				logger.Warn("execenv: could not repair a moved worktree", "path", dest, "output", strings.TrimSpace(out), "error", err)
			}
		}
		if nested.gitlink == "" {
			continue
		}
		// A committed gitlink stays, as the empty directory a checkout would
		// make. One that was only staged goes with its repository.
		committed, err := runGitStdout(nested.parent, "ls-tree", "-z", "HEAD", "--", nested.gitlink)
		if err != nil {
			return err
		}
		if strings.HasPrefix(committed, "160000 ") {
			err = os.Mkdir(nested.dir, 0o755)
		} else {
			_, err = runGit(nested.parent, "update-index", "--force-remove", "--", nested.gitlink)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
