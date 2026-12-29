package execenv

import (
	"fmt"
	"log/slog"
	"os"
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
	s := nestedRepositories{checkout: checkout, gitDir: gitDir, holding: NestedRepositoriesDir(entryRoot), logger: logger}
	return s.setAside(checkout)
}

type nestedRepositories struct {
	checkout string
	gitDir   string
	holding  string
	batch    string
	logger   *slog.Logger
}

// setAside handles repo, which is the checkout or one of its submodules.
func (s *nestedRepositories) setAside(repo string) error {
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
			if err := s.setAside(dir); err != nil {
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
			if err := s.move(filepath.Join(repo, filepath.FromSlash(path))); err != nil {
				return err
			}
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
		} else if !initialized {
			continue
		}
		if err := s.move(dir); err != nil {
			return err
		}
		// A committed gitlink stays, as the empty directory a checkout would
		// make. One that was only staged goes with its repository.
		committed, err := runGitStdout(repo, "ls-tree", "-z", "HEAD", "--", path)
		if err != nil {
			return err
		}
		if committed != "" {
			err = os.Mkdir(dir, 0o755)
		} else {
			_, err = runGit(repo, "update-index", "--force-remove", "--", path)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *nestedRepositories) move(dir string) error {
	rel, err := filepath.Rel(s.checkout, dir)
	if err != nil {
		return err
	}
	// A .git file points elsewhere. Resolve it before the move breaks a
	// relative pointer.
	dotGit, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil {
		return fmt.Errorf("inspect nested repository %s: %w", rel, err)
	}
	var linkedGitDir string
	if dotGit.Mode().IsRegular() {
		if linkedGitDir, err = runGitTrimmed(dir, "rev-parse", "--absolute-git-dir"); err != nil {
			return fmt.Errorf("resolve nested repository %s: %w", rel, err)
		}
	}
	if s.batch == "" {
		if err := os.MkdirAll(s.holding, 0o700); err != nil {
			return err
		}
		if s.batch, err = os.MkdirTemp(s.holding, time.Now().UTC().Format("20060102T150405Z-")); err != nil {
			return err
		}
	}
	dest := filepath.Join(s.batch, rel)
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if err := os.Rename(dir, dest); err != nil {
		return fmt.Errorf("set aside nested repository %s: %w", rel, err)
	}
	if s.logger != nil {
		s.logger.Warn("execenv: moved a nested repository out of the persistent checkout", "path", rel, "saved_to", dest)
	}
	switch {
	case linkedGitDir == "":
	case withinModuleRoot(s.gitDir, linkedGitDir):
		// A submodule's Git directory goes away with the checkout, so the
		// saved copy takes it along.
		saved := filepath.Join(dest, ".git")
		if err := os.Remove(saved); err != nil {
			return err
		}
		if err := os.Rename(linkedGitDir, saved); err != nil {
			return fmt.Errorf("save the Git directory of %s: %w", rel, err)
		}
		if out, err := runGit(s.checkout, "config", "--file", filepath.Join(saved, "config"), "--unset", "core.worktree"); err != nil {
			return fmt.Errorf("detach the Git directory of %s: %s: %w", rel, strings.TrimSpace(out), err)
		}
	default:
		// A linked worktree: point its repository at the new place, or the
		// next prune drops the registration.
		if out, err := runGit(dest, "worktree", "repair"); err != nil && s.logger != nil {
			s.logger.Warn("execenv: could not repair a moved worktree", "path", dest, "output", strings.TrimSpace(out), "error", err)
		}
	}
	return nil
}
