package execenv

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	codexConversationIdentityFile = "conversation.json"
	codexConversationReclaimDir   = ".reclaim-"
	// codexIdentityScanBytes bounds how much of each rollout is read when
	// recovering the identity of a conversation enrolled before the identity
	// file existed. The task prompt carrying the agent and conversation IDs is
	// the first user turn, near the start of the rollout.
	codexIdentityScanBytes = 4 << 20
)

// CodexArchiveVerifier confirms, while the caller holds the conversation lock,
// that the conversation's provider history is preserved outside this machine.
// relative is anchor's path under the conversation homes root; anchor is one
// of the conversation's provider history files. A nil error is the only
// permission to delete conversation history.
type CodexArchiveVerifier func(ctx context.Context, relative, anchor string) error

// ErrCodexArchiveUnverified means deletion was otherwise allowed but the
// conversation's history could not be confirmed archived.
var ErrCodexArchiveUnverified = errors.New("Codex conversation history is not confirmed archived")

// codexArchiveAnchors are provider history files an archive verifier can
// resolve a conversation from, in preference order.
var codexArchiveAnchors = []string{"session_index.jsonl", "state_5.sqlite", "thread_history_1.sqlite"}

// verifyCodexConversationArchived must be called under the conversation lock.
func verifyCodexConversationArchived(ctx context.Context, root string, verify CodexArchiveVerifier) error {
	if verify == nil {
		return fmt.Errorf("%w: no archive verifier configured", ErrCodexArchiveUnverified)
	}
	anchor, err := codexArchiveAnchor(root)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCodexArchiveUnverified, err)
	}
	relative, err := filepath.Rel(filepath.Dir(filepath.Dir(root)), anchor)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCodexArchiveUnverified, err)
	}
	if err := verify(ctx, filepath.ToSlash(relative), anchor); err != nil {
		return fmt.Errorf("%w: %v", ErrCodexArchiveUnverified, err)
	}
	return nil
}

func codexArchiveAnchor(root string) (string, error) {
	gens := filepath.Join(root, "generations")
	entries, err := os.ReadDir(gens)
	if err != nil {
		return "", err
	}
	for _, name := range codexArchiveAnchors {
		for _, entry := range entries {
			if !entry.IsDir() || !validCodexStateDigest(entry.Name()) {
				continue
			}
			path := filepath.Join(gens, entry.Name(), name)
			if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
				return path, nil
			}
		}
	}
	for _, entry := range entries {
		if !entry.IsDir() || !validCodexStateDigest(entry.Name()) {
			continue
		}
		var found string
		_ = filepath.WalkDir(filepath.Join(gens, entry.Name(), "sessions"), func(path string, d fs.DirEntry, err error) error {
			if err != nil || found != "" {
				return nil
			}
			if d.Type().IsRegular() && strings.HasPrefix(d.Name(), "rollout-") && filepath.Ext(d.Name()) == ".jsonl" {
				found = path
				return filepath.SkipAll
			}
			return nil
		})
		if found != "" {
			return found, nil
		}
	}
	return "", errors.New("conversation has no provider history file to verify")
}

// CodexConversationIdentity names the server objects that own a conversation
// home. Its digest is the conversation directory name.
type CodexConversationIdentity struct {
	WorkspaceID string `json:"workspace_id"`
	AgentID     string `json:"agent_id"`
	Kind        string `json:"kind"` // GCKindIssue, GCKindChat or GCKindDoc
	ID          string `json:"id"`
}

func (id CodexConversationIdentity) digest() string {
	return codexStateDigest(id.WorkspaceID, id.AgentID, id.Kind, id.ID)
}

// CodexConversation is one conversation root found by the lifecycle GC.
// Identity is nil when the root predates identity files and has not been
// recovered yet.
type CodexConversation struct {
	Root     string
	Identity *CodexConversationIdentity
}

func readCodexConversationIdentity(root string) (*CodexConversationIdentity, error) {
	path := filepath.Join(root, codexConversationIdentityFile)
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid Codex conversation identity: %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var id CodexConversationIdentity
	if err := json.Unmarshal(data, &id); err != nil || id.digest() != filepath.Base(root) {
		return nil, fmt.Errorf("Codex conversation identity does not match its directory: %s", path)
	}
	return &id, nil
}

// ensureCodexConversationIdentity must be called under the conversation lock.
func ensureCodexConversationIdentity(root string, id CodexConversationIdentity) error {
	if id.digest() != filepath.Base(root) {
		return fmt.Errorf("Codex conversation identity does not match its directory: %s", root)
	}
	existing, err := readCodexConversationIdentity(root)
	if err == nil {
		if *existing != id {
			return fmt.Errorf("Codex conversation identity changed: %s", root)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	data, _ := json.Marshal(id)
	return writeFileAtomic(filepath.Join(root, codexConversationIdentityFile), data, 0o600)
}

// ListCodexConversations returns the profile's conversation roots without
// taking their locks. Callers re-validate under the lock before acting.
func ListCodexConversations(profile string) ([]CodexConversation, error) {
	namespace, err := codexConversationNamespaceForGC(profile)
	if err != nil || namespace == "" {
		return nil, err
	}
	entries, err := os.ReadDir(namespace)
	if err != nil {
		return nil, err
	}
	out := make([]CodexConversation, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !validCodexStateDigest(entry.Name()) {
			continue
		}
		root := filepath.Join(namespace, entry.Name())
		conv := CodexConversation{Root: root}
		if id, err := readCodexConversationIdentity(root); err == nil {
			conv.Identity = id
		}
		out = append(out, conv)
	}
	return out, nil
}

// codexConversationNamespaceForGC returns "" when the namespace does not exist
// and rejects linked state roots, which GC must never follow.
func codexConversationNamespaceForGC(profile string) (string, error) {
	namespace, err := codexConversationNamespace(profile, false)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	for _, path := range []string{filepath.Dir(namespace), namespace} {
		fi, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("Codex conversation state root is not a real directory: %s", path)
		}
	}
	return namespace, nil
}

var codexUUIDPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// RecoverCodexConversationIdentity identifies a conversation enrolled before
// identity files existed. Candidate IDs come from the head of its rollouts and
// are accepted only when they reproduce the directory digest exactly, so a
// misleading transcript can at worst leave the conversation unidentified.
// It returns nil without error when no candidate matches or the conversation
// is busy.
func RecoverCodexConversationIdentity(root string, workspaceIDs []string) (*CodexConversationIdentity, error) {
	name := filepath.Base(root)
	if !validCodexStateDigest(name) || len(workspaceIDs) == 0 {
		return nil, nil
	}
	candidates, err := codexRolloutUUIDs(filepath.Join(root, "generations"))
	if err != nil {
		return nil, err
	}
	var found *CodexConversationIdentity
search:
	for _, ws := range workspaceIDs {
		for _, agent := range candidates {
			for _, kind := range []string{string(GCKindIssue), string(GCKindChat), string(GCKindDoc)} {
				for _, id := range candidates {
					c := CodexConversationIdentity{WorkspaceID: ws, AgentID: agent, Kind: kind, ID: id}
					if c.digest() == name {
						found = &c
						break search
					}
				}
			}
		}
	}
	if found == nil {
		return nil, nil
	}
	lock, err := lockCodexConversation(root)
	if errors.Is(err, ErrCodexConversationBusy) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer releaseLockFile(lock)
	if err := ensureCodexConversationIdentity(root, *found); err != nil {
		return nil, err
	}
	return found, nil
}

func codexRolloutUUIDs(generations string) ([]string, error) {
	fi, err := os.Lstat(generations)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("invalid Codex generations directory: %s", generations)
	}
	seen := map[string]bool{}
	var out []string
	err = filepath.WalkDir(generations, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		// WalkDir does not follow links; only regular rollout files are read.
		if !d.Type().IsRegular() || !strings.HasPrefix(d.Name(), "rollout-") || filepath.Ext(d.Name()) != ".jsonl" {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		head, _ := io.ReadAll(io.LimitReader(f, codexIdentityScanBytes))
		f.Close()
		for _, m := range codexUUIDPattern.FindAll(bytes.ToLower(head), -1) {
			if s := string(m); !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
		return nil
	})
	return out, err
}

// codexConversationLastActivity must be called under the conversation lock.
// Only daemon-written state counts: the lock file is touched at every claim
// and release, and every run that produced a session rewrites its binding.
// Provider files inside generations are not a usage signal; opening a Codex
// SQLite database from any process creates its -wal/-shm files and refreshes
// the generation's timestamps without the conversation being used.
func codexConversationLastActivity(root string) time.Time {
	newest, _ := dirStat(filepath.Join(root, "bindings"))
	if fi, err := os.Lstat(filepath.Join(root, "lease.lock")); err == nil && fi.ModTime().After(newest) {
		newest = fi.ModTime()
	}
	return newest
}

func touchCodexConversation(root string) {
	now := time.Now()
	_ = os.Chtimes(filepath.Join(root, "lease.lock"), now, now)
}

// ReclaimCodexConversation removes a whole conversation root idle past
// retention, and only after verify confirms its history is archived; an
// unconfirmed conversation returns ErrCodexArchiveUnverified and stays. With retired set, the caller has established that the owning
// issue/chat/doc no longer needs the conversation; the identity is re-checked
// under the lock. With retired nil, only a conversation that never bound a
// session is removed: without a binding nothing can resume from it.
//
// The root is renamed away while the lock is held, so a concurrent claimer
// either waits on the lock and then sees the inode change, or recreates a new
// conversation at the canonical path. Quarantined conversations (active.json
// present) and unreadable binding state are never reclaimed.
func ReclaimCodexConversation(ctx context.Context, root string, retired *CodexConversationIdentity, retention time.Duration, now time.Time, verify CodexArchiveVerifier) (reclaimed bool, bytesFreed int64, err error) {
	if retention <= 0 || !validCodexStateDigest(filepath.Base(root)) {
		return false, 0, nil
	}
	fi, err := os.Lstat(root)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return false, 0, err
	}
	lock, err := lockCodexConversation(root)
	if errors.Is(err, ErrCodexConversationBusy) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	locked := true
	defer func() {
		if locked {
			releaseLockFile(lock)
		}
	}()
	if _, err := os.Lstat(filepath.Join(root, "active.json")); !os.IsNotExist(err) {
		return false, 0, nil
	}
	bound, err := codexBoundGenerations(root)
	if err != nil {
		return false, 0, fmt.Errorf("unreadable Codex bindings: %w", err)
	}
	if retired == nil {
		if len(bound) > 0 {
			return false, 0, nil
		}
	} else {
		current, err := readCodexConversationIdentity(root)
		if err != nil {
			return false, 0, err
		}
		if *current != *retired {
			return false, 0, fmt.Errorf("Codex conversation identity changed before reclaim: %s", root)
		}
	}
	last := codexConversationLastActivity(root)
	if last.IsZero() || now.Sub(last) <= retention {
		return false, 0, nil
	}
	if err := verifyCodexConversationArchived(ctx, root, verify); err != nil {
		return false, 0, err
	}
	_, size := dirStat(root)
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return false, 0, err
	}
	doomed := filepath.Join(filepath.Dir(root), codexConversationReclaimDir+filepath.Base(root)+"-"+hex.EncodeToString(nonce[:]))
	if err := os.Rename(root, doomed); err != nil {
		return false, 0, err
	}
	releaseLockFile(lock)
	locked = false
	if err := os.RemoveAll(doomed); err != nil {
		// Detached from the canonical path already; the next cycle finishes it.
		return true, size, fmt.Errorf("remove retired Codex conversation %s: %w", doomed, err)
	}
	return true, size, nil
}

// RemoveDetachedCodexConversations finishes reclaims interrupted after the
// rename. Those directories are no longer reachable by any claim.
func RemoveDetachedCodexConversations(profile string, logger *slog.Logger) (removed int, bytesFreed int64) {
	namespace, err := codexConversationNamespaceForGC(profile)
	if err != nil || namespace == "" {
		return 0, 0
	}
	entries, err := os.ReadDir(namespace)
	if err != nil {
		return 0, 0
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), codexConversationReclaimDir) {
			continue
		}
		path := filepath.Join(namespace, entry.Name())
		_, size := dirStat(path)
		if err := os.RemoveAll(path); err != nil {
			logger.Warn("remove detached Codex conversation failed", "path", path, "error", err)
			continue
		}
		removed++
		bytesFreed += size
	}
	return removed, bytesFreed
}
