package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// codexArchiveVerifier runs the configured archive verifier for one Codex
// conversation. Only exit 0 with a final JSON line carrying "archived": true
// and every configured expected field counts as confirmation; anything else,
// including a timeout, keeps the conversation. Returns nil when no verifier is
// configured, which disables every deletion of Codex conversation history.
func (d *Daemon) codexArchiveVerifier() execenv.CodexArchiveVerifier {
	command := d.cfg.GCCodexArchiveVerifyCommand
	if len(command) == 0 {
		return nil
	}
	expect := d.cfg.GCCodexArchiveVerifyExpect
	timeout := d.cfg.GCCodexArchiveVerifyTimeout
	return func(ctx context.Context, relative, anchor string) error {
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		args := append(append([]string{}, command[1:]...), relative, anchor)
		cmd := exec.CommandContext(ctx, command[0], args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		// A descendant that inherited stdout must not hold GC (and the
		// conversation lock) past the timeout once the verifier is killed.
		cmd.WaitDelay = time.Second
		runErr := cmd.Run()
		if ctx.Err() != nil {
			return fmt.Errorf("archive verifier: %w", ctx.Err())
		}
		if runErr != nil {
			return fmt.Errorf("archive verifier: %w: %s", runErr, lastLine(stdout.String()+stderr.String()))
		}
		return checkCodexArchiveReceipt(stdout.String(), expect)
	}
}

func checkCodexArchiveReceipt(stdout string, expect map[string]string) error {
	var receipt map[string]any
	if err := json.Unmarshal([]byte(lastLine(stdout)), &receipt); err != nil {
		return fmt.Errorf("archive verifier output is not a JSON object: %w", err)
	}
	if archived, _ := receipt["archived"].(bool); !archived {
		return errors.New(`archive verifier did not report "archived": true`)
	}
	for key, want := range expect {
		if got, _ := receipt[key].(string); got != want {
			return fmt.Errorf("archive verifier field %q is %q, want %q", key, got, want)
		}
	}
	return nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return s
}
