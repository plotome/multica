package execenv

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const codexConversationHomesRoot = "multica-homes-v1"

// ErrCodexConversationBusy means a live lease must be released before takeover.
// It does not include quarantined or corrupt state, which must not be retried.
var ErrCodexConversationBusy = errors.New("Codex conversation is already running")

// CodexConversationHomeParams deliberately separates execution identity from
// conversation identity. Fresh sessions get a new generation; resumes resolve
// a binding written only after the provider has produced a durable rollout.
type CodexConversationHomeParams struct {
	Profile, WorkspaceID, TaskID, ResumeSessionID string
	Task                                          TaskContextForEnv
}

// CodexConversationHomeLease belongs to the DAEMON, never its preparation helper.
// Keep it until the provider and its tools have exited and results are drained.
type CodexConversationHomeLease struct {
	mu                     sync.Mutex // status pinning may bind concurrently with terminal cleanup
	root, home, generation string
	lock                   *os.File
}

func codexStateDigest(parts ...string) string {
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validCodexStateDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && hex.EncodeToString(b) == s
}

func codexConversationIdentity(p CodexConversationHomeParams) *CodexConversationIdentity {
	kind, id := "issue", p.Task.IssueID
	if id == "" {
		kind, id = "chat", p.Task.ChatSessionID
	}
	if id == "" {
		kind, id = "doc", p.Task.DocID
	}
	if p.WorkspaceID == "" || p.Task.AgentID == "" || id == "" || p.TaskID == "" {
		return nil
	}
	return &CodexConversationIdentity{WorkspaceID: p.WorkspaceID, AgentID: p.Task.AgentID, Kind: kind, ID: id}
}

// privateCodexChild accepts only an actual directory, not a link into another
// conversation. Parents are constructed a component at a time from a canonical
// shared home. This is isolation between normal executions, not a sandbox for
// hostile processes running as the same OS user.
func privateCodexChild(parent, name string) (string, error) {
	dir := filepath.Join(parent, name)
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return "", err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("Codex state directory is not a real directory: %s", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func codexConversationNamespace(profile string, create bool) (string, error) {
	shared := resolveSharedCodexHome()
	if create {
		if err := os.MkdirAll(shared, 0o700); err != nil {
			return "", err
		}
	}
	shared, err := filepath.EvalSymlinks(shared)
	if err != nil {
		return "", err
	}
	if !create {
		return filepath.Join(shared, codexConversationHomesRoot, codexSessionStoreNamespace(profile)), nil
	}
	root, err := privateCodexChild(shared, codexConversationHomesRoot)
	if err != nil {
		return "", err
	}
	return privateCodexChild(root, codexSessionStoreNamespace(profile))
}

func lockCodexConversation(root string) (*os.File, error) {
	path := filepath.Join(root, "lease.lock")
	fi, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid Codex lease file: %s", path)
	}
	f, err := openLockFile(path)
	if err != nil {
		return nil, err
	}
	opened, statErr := f.Stat()
	actual, pathErr := os.Lstat(path)
	if statErr != nil || pathErr != nil || !actual.Mode().IsRegular() || !os.SameFile(opened, actual) {
		f.Close()
		return nil, fmt.Errorf("Codex lease file changed: %s", path)
	}
	ok, err := lockFileExclusiveNonBlocking(f)
	if err != nil || !ok {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %s", ErrCodexConversationBusy, root)
	}
	// GC retires a conversation by renaming its root away while holding this
	// lock. A claimer that opened the old lock file and acquired it afterwards
	// must not proceed against the retired inode; report busy so the handoff
	// loop retries and recreates the conversation at the canonical path.
	if actual, err := os.Lstat(path); err != nil || !os.SameFile(opened, actual) {
		releaseLockFile(f)
		return nil, fmt.Errorf("%w: %s", ErrCodexConversationBusy, root)
	}
	return f, nil
}

// ClaimCodexConversationHome enrolls new conversations without migrating old
// databases. A resume with no binding is legacy and returns nil. An existing
// binding with missing/corrupt state is an error, never a legacy fallback.
func ClaimCodexConversationHome(p CodexConversationHomeParams) (*CodexConversationHomeLease, error) {
	identity := codexConversationIdentity(p)
	if identity == nil {
		return nil, nil
	}
	namespace, err := codexConversationNamespace(p.Profile, true)
	if err != nil {
		return nil, err
	}
	root, err := privateCodexChild(namespace, identity.digest())
	if err != nil {
		return nil, err
	}
	lock, err := lockCodexConversation(root)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			releaseLockFile(lock)
		}
	}()
	boot := localCodexBoot()
	if err := recoverCodexActiveMarker(root, boot); err != nil {
		return nil, err
	}
	// GC needs the owning issue/chat/doc to retire the whole conversation; the
	// directory name is a one-way digest.
	if err := ensureCodexConversationIdentity(root, *identity); err != nil {
		return nil, err
	}
	bindings, err := privateCodexChild(root, "bindings")
	if err != nil {
		return nil, err
	}
	generation := codexStateDigest(p.TaskID)
	if p.ResumeSessionID != "" {
		path := filepath.Join(bindings, codexStateDigest(p.ResumeSessionID)+".json")
		fi, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("invalid Codex session binding: %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var binding struct {
			Generation string `json:"generation"`
		}
		if err := json.Unmarshal(data, &binding); err != nil || !validCodexStateDigest(binding.Generation) {
			return nil, fmt.Errorf("invalid Codex session binding: %s", path)
		}
		generation = binding.Generation
	}
	gens, err := privateCodexChild(root, "generations")
	if err != nil {
		return nil, err
	}
	home := filepath.Join(gens, generation)
	if p.ResumeSessionID != "" {
		fi, err := os.Lstat(home)
		if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("persisted Codex home unavailable; restore its cold backup or explicitly start a fresh session: %s", home)
		}
	}
	home, err = privateCodexChild(gens, generation)
	if err != nil {
		return nil, err
	}
	marker := codexActiveMarker{TaskID: p.TaskID, PID: os.Getpid()}
	if boot.valid() {
		marker.Boot = &boot
	}
	active, _ := json.Marshal(marker)
	if err := writeFileAtomic(filepath.Join(root, "active.json"), active, 0o600); err != nil {
		return nil, err
	}
	touchCodexConversation(root)
	keep = true
	return &CodexConversationHomeLease{root: root, home: home, generation: generation, lock: lock}, nil
}

func (l *CodexConversationHomeLease) Home() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.home
}

// StartFreshGeneration keeps the conversation lock continuously held. Callers
// must first confirm that no provider process is running. Prior bindings and
// provider-owned databases remain untouched for cold recovery.
func (l *CodexConversationHomeLease) StartFreshGeneration() error {
	if l == nil {
		return errors.New("no Codex home lease")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lock == nil {
		return errors.New("cannot rotate Codex home without an active lease")
	}
	gens, err := privateCodexChild(l.root, "generations")
	if err != nil {
		return err
	}
	var nonce [sha256.Size]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	generation := hex.EncodeToString(nonce[:])
	home := filepath.Join(gens, generation)
	// Exclusive creation: a fresh session must never inherit an existing DB.
	if err := os.Mkdir(home, 0o700); err != nil {
		return err
	}
	l.home, l.generation = home, generation
	return nil
}

// PrepareFreshCodexConversationHome refreshes only the new home, without
// replaying the worktree or mutating the previous generation's databases. It
// points installed, keyed by skill ID, at the new home's skill directories.
func PrepareFreshCodexConversationHome(home string, opts CodexHomeOptions, task TaskContextForEnv, logger *slog.Logger, installed map[string]string) ([]string, error) {
	opts.ConversationHome = true
	opts.PrivateReview = task.PrivateReview
	opts.ResumeSessionID = ""
	if err := prepareCodexHomeWithOpts(home, opts, logger); err != nil {
		return nil, err
	}
	return hydratePersistentCodexSkillsTracked(home, task.AgentSkills, task.DisabledRuntimeSkills, logger, installed)
}

func validateLeasedCodexHome(home string) error {
	canonical, err := filepath.EvalSymlinks(home)
	if err != nil || canonical != home || !validCodexStateDigest(filepath.Base(home)) || filepath.Base(filepath.Dir(home)) != "generations" {
		return fmt.Errorf("invalid leased Codex home: %s", home)
	}
	root := filepath.Dir(filepath.Dir(home))
	fi, err := os.Lstat(filepath.Join(root, "active.json"))
	if err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("Codex home has no execution lease: %s", home)
	}
	// The helper must not acquire/release the parent's lease. Verify that the
	// lock is held before touching configuration; a marker alone is insufficient.
	lock, err := lockCodexConversation(root)
	if err == nil {
		releaseLockFile(lock)
		return fmt.Errorf("Codex home execution lock is not held: %s", home)
	}
	if !errors.Is(err, ErrCodexConversationBusy) {
		return err
	}
	return nil
}

func (l *CodexConversationHomeLease) BindSession(sessionID string) error {
	if l == nil {
		return errors.New("no Codex home lease")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lock == nil || sessionID == "" {
		return errors.New("cannot bind Codex session without an active home lease")
	}
	path := filepath.Join(l.root, "bindings", codexStateDigest(sessionID)+".json")
	data, _ := json.Marshal(struct {
		Generation string `json:"generation"`
	}{l.generation})
	if prior, err := os.ReadFile(path); err == nil && string(prior) != string(data) {
		return errors.New("Codex session is already bound to a different home generation")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return writeFileAtomic(path, data, 0o600)
}

// Release is for orderly completion only. A dead daemon leaves active.json:
// losing an advisory lock does not prove orphaned provider children are gone.
func (l *CodexConversationHomeLease) Release() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lock == nil {
		return
	}
	now := time.Now()
	_ = os.Chtimes(l.home, now, now)
	touchCodexConversation(l.root)
	_ = os.Remove(filepath.Join(l.root, "active.json"))
	releaseLockFile(l.lock)
	l.lock = nil
}

// Quarantine releases the OS lock but deliberately retains active.json. Use
// when execution started but its process-tree cleanup could not be proven.
func (l *CodexConversationHomeLease) Quarantine() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lock == nil {
		return
	}
	releaseLockFile(l.lock)
	l.lock = nil
}

// codexBoundGenerations must be called under the conversation lock. Unknown or
// damaged binding state prevents GC rather than making a durable home disposable.
func codexBoundGenerations(root string) (map[string]bool, error) {
	dir := filepath.Join(root, "bindings")
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("invalid Codex bindings directory: %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	bound := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		if filepath.Ext(name) != ".json" || !validCodexStateDigest(name[:len(name)-len(".json")]) {
			return nil, fmt.Errorf("invalid Codex binding filename: %s", name)
		}
		fi, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("invalid Codex session binding: %s", name)
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		var binding struct {
			Generation string `json:"generation"`
		}
		if err := json.Unmarshal(data, &binding); err != nil || !validCodexStateDigest(binding.Generation) {
			return nil, fmt.Errorf("invalid Codex session binding: %s", name)
		}
		bound[binding.Generation] = true
	}
	return bound, nil
}

// PruneCodexConversationHomes shares the execution lock, never follows links,
// and never deletes the lock inode. TTL applies only to unbound generations:
// elapsed time does not prove the server has retired a resumable conversation.
// Old generations hold conversation history too, so nothing is deleted until
// verify confirms the conversation is archived; unverified counts the
// conversations that had expired generations but no such confirmation.
func PruneCodexConversationHomes(ctx context.Context, profile string, retention time.Duration, now time.Time, verify CodexArchiveVerifier, logger *slog.Logger) (removed, unverified int, bytesFreed int64) {
	if retention <= 0 {
		return
	}
	namespace, err := codexConversationNamespace(profile, false)
	if err != nil {
		return
	}
	// Reject linked state roots on the read-only GC path too.
	for _, path := range []string{filepath.Dir(namespace), namespace} {
		fi, err := os.Lstat(path)
		if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return
		}
	}
	entries, err := os.ReadDir(namespace)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !validCodexStateDigest(entry.Name()) {
			continue
		}
		root := filepath.Join(namespace, entry.Name())
		lock, err := lockCodexConversation(root)
		if err != nil {
			continue
		}
		func() {
			defer releaseLockFile(lock)
			if _, err := os.Lstat(filepath.Join(root, "active.json")); !os.IsNotExist(err) {
				return
			}
			bound, err := codexBoundGenerations(root)
			if err != nil {
				logger.Warn("skip Codex home GC with unreadable bindings", "root", root, "error", err)
				return
			}
			gens := filepath.Join(root, "generations")
			fi, err := os.Lstat(gens)
			if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
				return
			}
			homes, err := os.ReadDir(gens)
			if err != nil {
				return
			}
			type expired struct {
				path string
				size int64
			}
			var doomed []expired
			for _, home := range homes {
				if !home.IsDir() || !validCodexStateDigest(home.Name()) {
					continue
				}
				if bound[home.Name()] {
					continue
				}
				path := filepath.Join(gens, home.Name())
				newest, size := dirStat(path)
				if newest.IsZero() || now.Sub(newest) <= retention {
					continue
				}
				doomed = append(doomed, expired{path, size})
			}
			if len(doomed) == 0 {
				return
			}
			if err := verifyCodexConversationArchived(ctx, root, verify); err != nil {
				unverified++
				logger.Debug("keep expired Codex generations", "root", root, "error", err)
				return
			}
			for _, home := range doomed {
				path, size := home.path, home.size
				if err := os.RemoveAll(path); err != nil {
					logger.Warn("prune Codex home failed", "error", err)
					continue
				}
				removed++
				bytesFreed += size
			}
		}()
	}
	return
}
