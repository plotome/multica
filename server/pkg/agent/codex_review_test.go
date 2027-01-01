package agent

import (
	"log/slog"
	"testing"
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
