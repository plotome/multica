package daemon

import (
	"context"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// A run's tokens and conversation have to reach the server however the run
// ends. agy reports usage per step, so a run the daemon stops has it too.
func TestAntigravityRunReportsUsageAndSessionHoweverItEnds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}
	t.Parallel()
	const (
		session = "0a000000-0000-4000-8000-000000000001"
		// The step is emitted twice and the result's usage is cumulative over
		// the resumed conversation: neither may be billed on top.
		step = `{"event":"step_update","step_update":{"conversation_id":"` + session + `","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"working","usage":{"input_tokens":100,"output_tokens":7,"cache_read_tokens":40}}}`
		head = `{"event":"init","conversation_id":"` + session + `","init":{"model":"main-model"}}` + "\n" +
			`{"event":"step_update","step_update":{"conversation_id":"` + session + `","step_index":0,"state":"DONE","step_type":"user_input"}}` + "\n" +
			step + "\n" + step + "\n"
		usage = `"usage":{"input_tokens":900,"output_tokens":70,"cache_read_tokens":400}`
	)
	for _, tc := range []struct {
		name, tail, status, err string
		cancel                  bool
	}{
		{name: "completed", status: "completed",
			tail: `out '{"event":"result","result":{"conversation_id":"` + session + `","status":"SUCCESS","response":"working",` + usage + `}}'`},
		{name: "failed", status: "failed", err: "provider failed",
			tail: `out '{"event":"result","result":{"conversation_id":"` + session + `","status":"ERROR","error":"provider failed",` + usage + `}}'; exit 1`},
		{name: "idle watchdog", status: "idle_watchdog", err: "force-stopped by idle watchdog", tail: "exec sleep 60"},
		{name: "cancelled", status: "cancelled", err: "cancelled by upstream", tail: "exec sleep 60", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "agy")
			script := "#!/bin/sh\nout() { printf '%s\\n' \"$1\"; }\ncat <<'JSONL'\n" + head + "JSONL\n" + tc.tail + "\n"
			writeTestExecutable(t, path, []byte(script))
			backend, err := agent.New("antigravity", agent.Config{ExecutablePath: path, Logger: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			d := newTestDaemon(t)
			d.cfg.AgentIdleWatchdog = time.Minute
			if tc.status == "idle_watchdog" {
				d.cfg.AgentIdleWatchdog = 2 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			if tc.cancel {
				time.AfterFunc(2*time.Second, cancel)
			}

			result, _, err := d.executeAndDrain(ctx, backend, "p", agent.ExecOptions{}, slog.New(slog.DiscardHandler), "agy-"+tc.status, "", new(atomic.Int32))
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != tc.status || !strings.Contains(result.Error, tc.err) {
				t.Fatalf("result = %q %q, want %q %q", result.Status, result.Error, tc.status, tc.err)
			}
			want := agent.TokenUsage{InputTokens: 100, OutputTokens: 7, CacheReadTokens: 40}
			if len(result.Usage) != 1 || result.Usage["main-model"] != want {
				t.Fatalf("usage = %+v, want %+v", result.Usage, want)
			}
			if result.SessionID != session {
				t.Fatalf("session = %q, want %q", result.SessionID, session)
			}
		})
	}
}
