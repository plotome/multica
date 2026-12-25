package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

const (
	agyQuotaMessage = `Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h33m31s.`
	agyQuotaLogLine = `E1225 18:23:25.449961 1700 errorreport.go:271] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): ` +
		agyQuotaMessage + `: RESOURCE_EXHAUSTED (code 429): ` + agyQuotaMessage
	agyOtherLogLine = `E1225 18:23:25.449961 1700 errorreport.go:271] agent executor error: model output error: model output must contain either output text or tool calls`

	agyStallInit    = `{"event":"init","conversation_id":"` + agyMainID + `","init":{"model":"main-model"}}`
	agyStallInput   = `{"event":"step_update","step_update":{"conversation_id":"` + agyMainID + `","step_index":0,"state":"DONE","step_type":"user_input"}}`
	agyStallWaiting = `{"event":"step_update","step_update":{"conversation_id":"` + agyMainID + `","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"waiting","usage":{"input_tokens":100,"output_tokens":7,"cache_read_tokens":40}}}`
	agyStallMessage = `{"event":"step_update","step_update":{"conversation_id":"` + agyMainID + `","step_index":2,"state":"DONE","step_type":"system_message"}}`
	agyStallError   = `{"event":"step_update","step_update":{"conversation_id":"` + agyMainID + `","step_index":3,"state":"DONE","step_type":"error_message"}}`
)

// runAgyStallScript runs a fake agy whose body can call `out <json>` for a
// stream event and `log <line>` for a line in the per-run log.
func runAgyStallScript(t *testing.T, grace time.Duration, body string) (Result, *Session) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}
	path := filepath.Join(t.TempDir(), "agy")
	writeTestExecutable(t, path, []byte(`#!/bin/sh
logfile=""
while [ $# -gt 0 ]; do
  case "$1" in
    --log-file) logfile="$2"; shift 2 ;;
    *) shift ;;
  esac
done
out() { printf '%s\n' "$1"; }
log() { printf '%s\n' "$1" >> "$logfile"; }
`+body))
	backend, err := New("antigravity", Config{ExecutablePath: path, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatal(err)
	}
	backend.(*antigravityBackend).quotaStallGrace = grace
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "prompt-ignored", ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for range session.Messages {
	}
	return <-session.Result, session
}

func shellLines(command string, lines ...string) string {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(command + " '" + line + "'\n")
	}
	return b.String()
}

// agy hangs without a result when the main conversation is refused for quota
// while a subagent's error message is still queued for it.
func TestAntigravityBackendEndsRunStalledOnQuota(t *testing.T) {
	t.Parallel()
	result, session := runAgyStallScript(t, 300*time.Millisecond,
		shellLines("out", agyStallInit, agyStallInput, agyStallWaiting, agyStallMessage)+
			shellLines("log", agyQuotaLogLine, agyQuotaLogLine)+
			shellLines("out", agyStallError)+
			"exec sleep 60\n")

	if result.Status != "failed" {
		t.Fatalf("status = %q, want failed (error %q)", result.Status, result.Error)
	}
	if got := taskfailure.Classify(result.Error); got != taskfailure.ReasonAgentProviderQuotaLimit {
		t.Fatalf("Classify(%q) = %q, want the quota limit", result.Error, got)
	}
	now := time.Now()
	reset, ok := taskfailure.QuotaResetAt(result.Error, now)
	if !ok || reset.Before(now.Add(93*time.Minute)) || reset.After(now.Add(95*time.Minute)) {
		t.Fatalf("reset = %v, %v from %q", reset, ok, result.Error)
	}
	if want := (TokenUsage{InputTokens: 100, OutputTokens: 7, CacheReadTokens: 40}); result.Usage["main-model"] != want {
		t.Fatalf("usage = %+v, want %+v", result.Usage, want)
	}
	if result.SessionID != agyMainID {
		t.Fatalf("session = %q, want %q", result.SessionID, agyMainID)
	}
	if !session.TerminalObserved() {
		t.Fatal("a quota refusal is the run's own outcome")
	}
}

func TestAntigravityQuotaStallLeavesOtherRunsAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		log   []string
		steps []string
		want  bool
	}{
		{name: "silent after a refusal", log: []string{agyQuotaLogLine}, steps: []string{"system_message", "error_message"}, want: true},
		{name: "moved on after a refusal", log: []string{agyQuotaLogLine}, steps: []string{"error_message", "agent_response"}},
		{name: "woken again after a refusal", log: []string{agyQuotaLogLine}, steps: []string{"error_message", "system_message"}},
		{name: "another error", log: []string{agyOtherLogLine}, steps: []string{"error_message"}},
		{name: "another error after a subagent's refusal", log: []string{agyQuotaLogLine, agyOtherLogLine}, steps: []string{"error_message"}},
		{name: "waiting on subagents", log: []string{agyQuotaLogLine}, steps: []string{"agent_response"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logPath := filepath.Join(t.TempDir(), "agy.log")
			if err := os.WriteFile(logPath, []byte(strings.Join(tc.log, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stopped := make(chan struct{})
			stall := &antigravityQuotaStall{logPath: logPath, grace: 100 * time.Millisecond, stop: func() { close(stopped) }}
			for _, kind := range tc.steps {
				stall.observe(&antigravityStreamStepUpdate{StepType: kind, State: "DONE"})
			}
			if tc.want {
				<-stopped
			} else {
				select {
				case <-stopped:
				case <-time.After(500 * time.Millisecond):
				}
			}
			if refusal := stall.close(); (refusal != "") != tc.want {
				t.Fatalf("refusal = %q, want stopped = %v", refusal, tc.want)
			}
		})
	}
}

func TestAntigravityElapseQuotaReset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in      string
		elapsed time.Duration
		want    string
	}{
		{"Individual quota reached. Resets in 1h33m31s.", 10 * time.Minute, "Individual quota reached. Resets in 1h23m31s."},
		{"Individual quota reached. Resets in 22s.", time.Minute, "Individual quota reached. Resets in 1s."},
		{"Individual quota reached.", time.Minute, "Individual quota reached."},
	} {
		if got := antigravityElapseQuotaReset(tc.in, tc.elapsed); got != tc.want {
			t.Errorf("antigravityElapseQuotaReset(%q, %s) = %q, want %q", tc.in, tc.elapsed, got, tc.want)
		}
	}
}
