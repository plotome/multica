package execenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

type codexRecoveryBoot struct {
	Host    string `json:"host"`
	Session string `json:"session"`
}

func (b codexRecoveryBoot) valid() bool {
	session, err := uuid.Parse(b.Session)
	return validCodexStateDigest(b.Host) && err == nil && session != uuid.Nil && session.String() == b.Session
}

type codexActiveMarker struct {
	TaskID string             `json:"task_id"`
	PID    int                `json:"daemon_pid"`
	Boot   *codexRecoveryBoot `json:"boot,omitempty"`
}

// Called only while holding lease.lock. Only a different boot on the same
// machine proves that even detached children from the old execution are gone.
func recoverCodexActiveMarker(root string, boot codexRecoveryBoot) error {
	path := filepath.Join(root, "active.json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err == nil {
		err = archivePriorCodexBootMarker(path, info, boot)
	}
	if err == nil {
		return nil
	}
	return fmt.Errorf("Codex conversation has an unclean execution at %q: %w. "+
		"Confirm the old daemon and its provider and tool processes have exited (if uncertain, drain tasks and reboot the host). "+
		"Then hold lease.lock, back up the conversation, move active.json aside, and retry. "+
		"See docs/codex-conversation-state.md#rollout-and-recovery", path, err)
}

func archivePriorCodexBootMarker(path string, info os.FileInfo, boot codexRecoveryBoot) error {
	if !info.Mode().IsRegular() || info.Size() > 8192 {
		return errors.New("invalid execution marker")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var prior codexActiveMarker
	if err := json.Unmarshal(data, &prior); err != nil || prior.TaskID == "" || prior.PID <= 0 {
		return errors.New("invalid execution marker")
	}
	if prior.Boot == nil || !prior.Boot.valid() || !boot.valid() || prior.Boot.Host != boot.Host {
		return fmt.Errorf("cannot establish a prior boot on this host (recorded daemon PID %d)", prior.PID)
	}
	if prior.Boot.Session == boot.Session {
		return fmt.Errorf("recorded daemon PID %d belongs to this boot; orphaned children may still be running", prior.PID)
	}
	archive, err := os.MkdirTemp(filepath.Dir(path), "recovered-active-")
	if err != nil {
		return fmt.Errorf("create execution marker archive: %w", err)
	}
	if err := os.Rename(path, filepath.Join(archive, "active.json")); err != nil {
		_ = os.Remove(archive)
		return fmt.Errorf("archive execution marker: %w", err)
	}
	return nil
}
