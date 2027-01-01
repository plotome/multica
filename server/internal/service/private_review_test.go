package service

import (
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestPrivateReviewNoDeliveryOrRetry(t *testing.T) {
	task := db.AgentTaskQueue{ID: testUUID(1), AgentID: testUUID(2), ChatSessionID: testUUID(3), MaxAttempts: 3, Context: []byte(`{"private_wake":true}`)}
	if !acceptsAutoRetry(task) {
		t.Fatal("ordinary wake lost retry support")
	}
	task.Context = []byte(`{"private_wake":true,"private_review_of":"12345678-1234-4234-8234-123456789abc"}`)
	if acceptsAutoRetry(task) {
		t.Fatal("review must not produce a retry child")
	}
	issue := db.AgentTaskQueue{IssueID: testUUID(4), MaxAttempts: 3, Context: task.Context}
	if !acceptsAutoRetry(issue) {
		t.Fatal("review metadata must not change issue retries")
	}
	// No DB access is needed to suppress a completion, even with a body.
	s := &TaskService{}
	for _, raw := range []string{`{}`, `{"output":"never deliver"}`} {
		if msg, err := s.writeChatCompletionOutcome(t.Context(), nil, task, []byte(raw)); err != nil || msg != nil {
			t.Fatalf("unexpected outcome: %v %v", msg, err)
		}
	}
	e := taskEvent(protocol.EventTaskFailed, "workspace", task, taskFailedFields("never deliver", "agent_error", false))
	payload := e.Payload.(map[string]any)
	if payload["error"] != nil || payload["failure_reason"] != nil || payload["task_id"] == nil {
		t.Fatal("only the lifecycle event may be visible")
	}
	if got := s.finalizeCancelledChatMessage(t.Context(), task, CancelTaskOptions{}); got != nil {
		t.Fatal("review cancellation created a draft")
	}
}
