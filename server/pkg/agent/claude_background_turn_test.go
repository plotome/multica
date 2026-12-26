package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Claude Code sends the SDK hook callbacks in every turn, including the turns
// a one-shot process opens on its own when a background task reports. If the
// daemon has closed stdin, the callback cannot be answered and the CLI cancels
// the tool call with "The user doesn't want to take this action right now",
// which the agent reads as the user stopping it.
//
// The session state the CLI reports decides when stdin may close, not its
// version, so every order is also run without a usable version.
func TestClaudeBackgroundTurnKeepsHookInputOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI fixture is POSIX-oriented")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	const notificationReply = "notification turn ran its tool"
	for _, tc := range []struct {
		name, variant, resumeID, want string
	}{
		{"task ends after the turn", "after_result", "", notificationReply},
		{"notification turn starts another task", "task_outlives_turn", "", notificationReply},
		// A task can finish while the main turn's last model call is still in
		// flight: its notification comes before the main result, and the turn
		// that handles it follows with no idle in between.
		{"task ends before the main result", "enqueued_before_result", "", notificationReply},
		{"two tasks end before the main result", "two_enqueued_before_result", "", notificationReply},
		// On --resume, a task the previous process left running is reported as
		// stopped and answered before the queued prompt starts. That result is
		// not this turn's; taking it would close stdin under the real turn.
		{"orphaned task notification on resume", "resume_orphan", "claude-resumed", "reply to do the work"},
	} {
		for _, version := range []string{"2.1.354", "", "unknown"} {
			t.Run(tc.name+"/version="+version, func(t *testing.T) {
				t.Parallel()
				b, err := New("claude", Config{
					ExecutablePath: self,
					CLIVersion:     version,
					Logger:         discard,
					Env: map[string]string{
						"CLAUDE_FAKE_MODE":               "background_turn",
						"CLAUDE_FAKE_BACKGROUND_VARIANT": tc.variant,
						"IS_SANDBOX":                     "1",
					},
				})
				if err != nil {
					t.Fatalf("New(claude): %v", err)
				}
				sess, err := b.Execute(context.Background(), "do the work", ExecOptions{
					Cwd:                  t.TempDir(),
					Model:                "claude-opus-5-5",
					ResumeSessionID:      tc.resumeID,
					Timeout:              10 * time.Second,
					EnableTaskSupplement: true,
					HandshakeTimeout:     2 * time.Second,
				})
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				for range sess.Messages {
				}
				if r := <-sess.Result; r.Status != "completed" || r.Output != tc.want {
					t.Fatalf("result = %+v, want completed with %q", r, tc.want)
				}
			})
		}
	}
}

// runFakeClaudeBackgroundTurn emits the background-task and session-state
// frames of the claude-code-2.1.346 fixtures, in orders those recordings do
// not all cover. Every hook waits for its reply; one that cannot be answered
// exits 41, the way the CLI cancels the tool call, and one that is refused
// exits 42.
func runFakeClaudeBackgroundTurn() {
	frames := make(chan map[string]any, 16)
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			var frame map[string]any
			if json.Unmarshal(scanner.Bytes(), &frame) == nil {
				frames <- frame
			}
		}
		close(frames)
	}()
	out := json.NewEncoder(os.Stdout)
	emit := func(frame map[string]any) {
		frame["session_id"] = "claude-background"
		_ = out.Encode(frame)
	}
	var queued []map[string]any
	next := func(match func(map[string]any) bool) (map[string]any, bool) {
		deadline := time.After(5 * time.Second)
		for {
			select {
			case frame, ok := <-frames:
				if !ok {
					return nil, false
				}
				if match(frame) {
					return frame, true
				}
				if frame["type"] == "user" {
					queued = append(queued, frame)
				}
			case <-deadline:
				os.Exit(40)
			}
		}
	}
	hook := func(requestID, event string) {
		msg := claudeSupplementHook(event, "")
		msg.RequestID = requestID
		_ = out.Encode(msg)
		frame, ok := next(func(f map[string]any) bool {
			resp, _ := f["response"].(map[string]any)
			return f["type"] == "control_response" && resp["request_id"] == requestID
		})
		if !ok {
			os.Exit(41)
		}
		if reply, _ := json.Marshal(frame); strings.Contains(string(reply), claudeDetachedReason) {
			os.Exit(42)
		}
	}
	state := func(s string) {
		emit(map[string]any{"type": "system", "subtype": "session_state_changed", "state": s})
	}
	tasks := func(ids ...string) {
		list := []any{}
		for _, id := range ids {
			list = append(list, map[string]any{"task_id": id, "run_id": "run-" + id, "task_type": "local_bash"})
		}
		emit(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": list})
	}
	notify := func(id string) {
		emit(map[string]any{"type": "system", "subtype": "task_notification", "task_id": id, "run_id": "run-" + id, "status": "completed"})
	}
	assistant := func(text string) {
		emit(map[string]any{"type": "assistant", "message": map[string]any{
			"id": "msg-" + text, "role": "assistant", "model": "claude-opus-5-5",
			"content": []any{map[string]any{"type": "text", "text": text}},
		}})
	}
	result := func(text string, origin map[string]any) {
		frame := map[string]any{"type": "result", "subtype": "success", "result": text, "is_error": false}
		if origin != nil {
			frame["origin"] = origin
		}
		emit(frame)
	}
	notificationOrigin := func(id string) map[string]any {
		return map[string]any{"kind": "task-notification", "producer": "session-task", "runId": "run-" + id}
	}
	notificationTurn := func(id string) {
		hook("ups-"+id, "UserPromptSubmit")
		emit(map[string]any{"type": "system", "subtype": "init"})
		hook("pre-"+id, "PreToolUse")
		assistant("notification turn ran its tool")
		hook("stop-"+id, "Stop")
		result("notification turn ran its tool", notificationOrigin(id))
	}

	first, ok := next(func(map[string]any) bool { return true })
	if !ok {
		os.Exit(10)
	}
	if first["type"] == "control_request" {
		_ = out.Encode(map[string]any{"type": "control_response", "response": map[string]any{
			"subtype": "success", "request_id": first["request_id"], "response": map[string]any{},
		}})
	} else {
		queued = append(queued, first)
	}
	variant := os.Getenv("CLAUDE_FAKE_BACKGROUND_VARIANT")
	state("running")
	if variant == "resume_orphan" {
		emit(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "orphan", "run_id": "run-orphan", "status": "stopped"})
		result("", notificationOrigin("orphan"))
	}
	var prompt map[string]any
	if len(queued) > 0 {
		prompt = queued[0]
	} else if prompt, ok = next(func(f map[string]any) bool { return f["type"] == "user" }); !ok {
		os.Exit(11)
	}
	id, _ := prompt["uuid"].(string)
	emit(map[string]any{"type": "command_lifecycle", "command_uuid": id, "state": "queued"})
	emit(map[string]any{"type": "command_lifecycle", "command_uuid": id, "state": "started"})
	hook("ups-own", "UserPromptSubmit")
	emit(map[string]any{"type": "system", "subtype": "init"})
	hook("pre-own", "PreToolUse")
	switch variant {
	case "after_result", "task_outlives_turn":
		tasks("bg1")
	case "enqueued_before_result":
		tasks("bg1")
		notify("bg1")
		tasks()
	case "two_enqueued_before_result":
		tasks("bg1", "bg2")
		notify("bg1")
		notify("bg2")
		tasks()
	}
	reply := "reply to " + promptText(prompt)
	assistant(reply)
	hook("stop-own", "Stop")
	result(reply, nil)
	emit(map[string]any{"type": "command_lifecycle", "command_uuid": id, "state": "completed"})

	switch variant {
	case "after_result":
		// The CLI goes idle, then the task ends: notification, the empty
		// list, and the turn the CLI opens for it.
		state("idle")
		notify("bg1")
		tasks()
		state("running")
		notificationTurn("bg1")
	case "task_outlives_turn":
		// A second task starts inside the notification turn of the first
		// and reports later in a turn of its own.
		state("idle")
		notify("bg1")
		tasks()
		state("running")
		tasks("bg2")
		notificationTurn("bg1")
		state("idle")
		notify("bg2")
		tasks()
		state("running")
		notificationTurn("bg2")
	case "enqueued_before_result":
		notificationTurn("bg1")
	case "two_enqueued_before_result":
		notificationTurn("bg1")
		notificationTurn("bg2")
	case "late_hook_after_eof":
		state("idle")
		// Wait until daemon closes stdin once idle, then emit a late hook
		// callback right before exiting (simulating a shutdown/late hook race).
		for range frames {
		}
		msg := claudeSupplementHook("Stop", "")
		msg.RequestID = "late-after-eof"
		_ = out.Encode(msg)
		return
	}
	state("idle")
	// Like the CLI, exit once stdin reaches EOF with nothing left to run.
	for range frames {
	}
}

func promptText(frame map[string]any) string {
	message, _ := frame["message"].(map[string]any)
	content, _ := message["content"].([]any)
	if len(content) == 0 {
		return ""
	}
	block, _ := content[0].(map[string]any)
	text, _ := block["text"].(string)
	return strings.TrimSpace(text)
}
