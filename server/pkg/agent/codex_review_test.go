package agent

import (
	"encoding/json"
	"log/slog"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodexPrivateReviewBarrier(t *testing.T) {
	for _, early := range []bool{false, true} {
		calls := 0
		c := &codexClient{waitForReviewers: true, onTurnDone: func(bool) { calls++ }}
		item := func(id, kind string) {
			c.handleItemNotification("item/completed", map[string]any{"item": map[string]any{"type": "subAgentActivity", "kind": kind, "agentThreadId": id}})
		}
		item("a", "started")
		item("b", "started")
		item("a", "completed")
		item("a", "completed")
		if early {
			c.finishAfterReviews(false)
		}
		if calls != 0 {
			t.Fatal("ended while a reviewer was active")
		}
		item("b", "completed")
		if !early {
			c.finishAfterReviews(false)
		}
		if calls != 1 || (c.getTurnError() != "") != early {
			t.Fatalf("early=%t, calls=%d err=%s", early, calls, c.getTurnError())
		}
	}
	calls := 0
	c := &codexClient{onTurnDone: func(bool) { calls++ }}
	c.handleItemNotification("item/completed", map[string]any{"item": map[string]any{"type": "subAgentActivity", "kind": "started", "agentThreadId": "a"}})
	c.finishAfterReviews(false)
	if calls != 1 {
		t.Fatal("ordinary task blocked")
	}
	c.waitForReviewers = true
	c.observeReview(map[string]any{"tool": "spawnAgent", "status": "completed", "receiverThreadIds": []any{"a"}})
	c.observeReview(map[string]any{"tool": "wait", "agentsStates": map[string]any{"a": map[string]any{"status": "completed"}}})
	c.finishAfterReviews(false)
	if calls != 2 || c.getTurnError() != "" {
		t.Fatal("completed review did not drain")
	}
}

func TestCodexPrivateReviewIncomplete(t *testing.T) {
	for _, finish := range []bool{false, true} {
		calls := 0
		c := &codexClient{cfg: Config{Logger: slog.Default()}, waitForReviewers: true, onTurnDone: func(bool) { calls++ }}
		c.handleRawNotification("turn/started", map[string]any{"turn": map[string]any{"id": "parent"}})
		launch := map[string]any{"item": map[string]any{"type": "collabAgentToolCall", "id": "call", "tool": "spawnAgent", "status": "failed", "receiverThreadIds": []any{}}}
		c.handleRawNotification("item/started", launch)
		if finish {
			c.handleRawNotification("item/completed", launch)
		}
		c.handleRawNotification("turn/completed", map[string]any{"turn": map[string]any{"id": "parent", "status": "completed"}})
		if calls != 1 || c.getTurnError() == "" {
			t.Fatalf("unverified launch, finished=%v", finish)
		}
	}
	c := &codexClient{waitForReviewers: true, legacyTurnID: "current"}
	c.observeLegacyReview("collab_agent_spawn_end", map[string]any{"new_thread_id": "a"})
	c.observeLegacyReview("collab_waiting_end", map[string]any{"turn_id": "old", "statuses": map[string]any{"a": "completed"}})
	if !c.pendingReviews["a"] {
		t.Fatal("stale review result counted")
	}
}

func TestCodexPrivateReviewDrainsAfterFailure(t *testing.T) {
	calls := 0
	c := &codexClient{waitForReviewers: true, onTurnDone: func(bool) { calls++ }}
	c.reviewStatus("one", "started")
	c.reviewStatus("two", "started")
	c.reviewStatus("one", "failed")
	c.finishAfterReviews(false)
	if calls != 0 {
		t.Fatal("failed reviewer stopped another review")
	}
	c.observeReview(map[string]any{"type": "subAgentActivity", "kind": "completed", "agentThreadId": "two"})
	if calls != 1 || c.getTurnError() == "" {
		t.Fatal("missing failure after draining")
	}
}

func TestCodexPrivateReviewReplay(t *testing.T) {
	calls := 0
	c := &codexClient{waitForReviewers: true, onTurnDone: func(bool) { calls++ }}
	c.handleEvent(map[string]any{"type": "task_started", "turn_id": "current"})
	c.handleEvent(map[string]any{"type": "task_complete", "turn_id": "old"})
	if calls != 0 {
		t.Fatal("stale parent completion")
	}
	event := func(id, tool string) {
		c.handleItemNotification("item/completed", map[string]any{"item": map[string]any{
			"id": id, "type": "collabAgentToolCall", "tool": tool, "status": "completed", "receiverThreadIds": []any{"a"},
			"agentsStates": map[string]any{"a": map[string]any{"status": "completed"}},
		}})
	}
	event("launch", "spawnAgent")
	event("first", "wait")
	event("again", "followupTask")
	event("first", "wait")
	if !c.pendingReviews["a"] {
		t.Fatal("old receipt settled follow-up")
	}
	event("second", "wait")
	c.finishAfterReviews(false)
	if calls != 1 || c.getTurnError() != "" {
		t.Fatal("fresh result rejected")
	}
}

func TestCodexPrivateReviewLegacyResume(t *testing.T) {
	calls := 0
	c := &codexClient{waitForReviewers: true, onTurnDone: func(bool) { calls++ }}
	c.handleEvent(map[string]any{"type": "task_started", "turn_id": "current"})
	c.handleEvent(map[string]any{"type": "collab_resume_begin", "call_id": "resume"})
	c.handleEvent(map[string]any{"type": "collab_resume_end", "call_id": "resume", "receiver_thread_id": "a"})
	c.handleEvent(map[string]any{"type": "collab_agent_spawn_end", "call_id": "spawn", "new_thread_id": "b"})
	c.handleEvent(map[string]any{"type": "collab_waiting_end", "call_id": "wait1", "statuses": map[string]any{"b": "completed"}})
	c.handleEvent(map[string]any{"type": "task_complete", "turn_id": "current"})
	if calls != 0 {
		t.Fatal("resumed reviewer was dropped")
	}
	c.handleEvent(map[string]any{"type": "collab_waiting_end", "call_id": "wait2", "statuses": map[string]any{"a": "completed"}})
	if calls != 1 || c.getTurnError() == "" {
		t.Fatal("did not drain after premature completion")
	}
}

func TestCodexPrivateReviewEvidence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX synthetic app server")
	}
	for _, tc := range []struct {
		name, mode, kind, stages string
		pass                     bool
	}{
		{"fresh", "none", "completed", "started,returned", true},
		{"implicit", "", "completed", "started,failed", false},
		{"fork", "all", "completed", "started,failed", false},
		{"failure", "none", "interrupted", "started,failed", false},
		{"unknown", "none", "unknown", "started,failed", false},
		{"missing", "", "", "none", false},
		{"foreign", "none", "completed", "started,failed", false},
		{"rebound", "none", "completed", "started,failed", false},
		{"wrong_rpc", "none", "completed", "started,failed", false},
		{"bad_namespace", "none", "completed", "started,failed", false},
		{"self", "none", "completed", "failed", false},
		{"missing_terminal_id", "none", "completed", "started,failed", false},
		{"conflict", "none", "completed", "started,failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `read line
echo '{"jsonrpc":"2.0","id":1,"result":{}}'
read line
read -r line
case "$line" in *thread/start*) ;; *) exit 2;; esac
case "$line" in *multi_agent_v2*) ;; *) exit 3;; esac
case "$line" in *'"experimentalRawEvents":true'*) ;; *) exit 4;; esac
echo '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"parent"}}}'
read line
echo '{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn"}}}'
echo '{"jsonrpc":"2.0","method":"turn/started","params":{"threadId":"parent","turn":{"id":"turn"}}}'
`
			if tc.kind != "" {
				args := map[string]string{"task_name": "child", "message": "synthetic"}
				if tc.mode != "" {
					args["fork_turns"] = tc.mode
				}
				raw, _ := json.Marshal(args)
				thread := "parent"
				if tc.name == "foreign" {
					thread = "foreign"
				}
				call, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "rawResponseItem/completed", "params": map[string]any{"threadId": thread, "turnId": "turn", "item": map[string]any{"type": "function_call", "name": "spawn_agent", "namespace": "collaboration", "call_id": "launch", "arguments": string(raw)}}})
				body += "printf '%s\\n' '" + string(call) + "'\n"
				body += `echo '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"parent","turnId":"turn","item":{"type":"subAgentActivity","id":"launch","agentThreadId":"child","kind":"started"}}}'
echo '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"parent","turnId":"turn","item":{"type":"subAgentActivity","id":"result","agentThreadId":"child","kind":"` + tc.kind + `"}}}'
`
			}
			body += `echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"parent","turn":{"id":"turn","status":"completed"}}}'
`
			switch tc.name {
			case "rebound":
				body = strings.Replace(body, "read line\necho '{\"jsonrpc\":\"2.0\",\"id\":3", "read line\necho '{\"jsonrpc\":\"2.0\",\"method\":\"turn/started\",\"params\":{\"threadId\":\"parent\",\"turn\":{\"id\":\"old\"}}}'\necho '{\"jsonrpc\":\"2.0\",\"id\":3", 1)
			case "wrong_rpc":
				body = strings.Replace(body, "\"id\":\"turn\"", "\"id\":\"old\"", 1)
			case "bad_namespace":
				body = strings.Replace(body, "collaboration", "other", 1)
			case "self":
				body = strings.ReplaceAll(body, "\"agentThreadId\":\"child\"", "\"agentThreadId\":\"parent\"")
			case "missing_terminal_id":
				body = strings.Replace(body, "\"id\":\"result\"", "\"id\":\"\"", 1)
			case "conflict":
				body = strings.Replace(body, "echo '{\"jsonrpc\":\"2.0\",\"method\":\"turn/completed", "echo '{\"jsonrpc\":\"2.0\",\"method\":\"item/completed\",\"params\":{\"threadId\":\"parent\",\"turnId\":\"turn\",\"item\":{\"type\":\"subAgentActivity\",\"id\":\"result\",\"agentThreadId\":\"child\",\"kind\":\"interrupted\"}}}'\necho '{\"jsonrpc\":\"2.0\",\"method\":\"turn/completed", 1)
			}
			var stages []string
			result := executeFakeCodex(t, writeFakeCodexAppServer(t, body), ExecOptions{ResumeSessionID: "old", Timeout: 5 * time.Second, WaitForReviewers: true, RequireFreshReview: true, OnReviewStage: func(stage string) { stages = append(stages, stage) }})
			if (result.Status == "completed") != tc.pass || strings.Join(stages, ",") != tc.stages {
				t.Fatalf("status=%s stages=%v error=%s", result.Status, stages, result.Error)
			}
		})
	}
}

func TestCodexPrivateReviewMixedEvents(t *testing.T) {
	for _, tc := range []struct{ name, version, status, wait string }{
		{"wrong target", "v1", "completed", "completed"},
		{"mixed", "v2", "completed", "completed"},
		{"failed wait", "v1", "completed", "failed"},
		{"late failure", "v1", "failed", "completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var last string
			proof := newReviewProof(ExecOptions{WaitForReviewers: true, RequireFreshReview: true, OnReviewStage: func(stage string) { last = stage }})
			proof.turn, proof.rpcTurn, proof.ended = "turn", "turn", true
			proof.parent = "parent"
			proof.calls["call"] = tc.version
			proof.launch("call", "child", tc.version)
			if tc.name == "late failure" {
				proof.complete("child", "v1")
			}
			target := "child"
			if tc.name == "wrong target" {
				target = "other"
			}
			proof.observeActivity(map[string]any{"tool": "wait", "senderThreadId": "parent", "receiverThreadIds": []any{target}, "status": tc.wait, "agentsStates": map[string]any{"child": map[string]any{"status": tc.status}}})
			if proof.finish(false) || last != "failed" {
				t.Fatal("unverified return")
			}
		})
	}
}
