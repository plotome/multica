package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// Exercise the output boundary even if the daemon reports an ordinary reply.
// Use a synthetic task without an enabled binding: silence must survive a
// host configuration change between dispatch and terminal delivery.
func TestPrivateReviewSilentOutcomes(t *testing.T) {
	for _, outcome := range []string{"complete", "fail", "cancel", "queued_cancel", "queued_clear"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			agentID, sid, _, daemonID := setupDirectChatSession(t, ctx, "silent test")
			var head string
			if outcome == "queued_clear" {
				// Bulk clear preserves the current turn, even in an all-queued session.
				head = sendDirectChat(t, ctx, agentID, sid, "current")
				markTaskRunning(t, ctx, head)
			}
			tx, err := testPool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			task, err := testHandler.TaskService.EnqueueAutomatedChatTurnTx(ctx, testHandler.Queries.WithTx(tx), service.AutomatedChatTurnParams{
				ChatSessionID: parseUUID(sid), RequesterID: parseUUID(testUserID), Content: "fixed instruction",
				TaskContext: []byte(`{"private_wake":true,"private_review_of":"12345678-1234-4234-8234-123456789abc"}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			id := task.ID.String()
			if outcome != "queued_cancel" && outcome != "queued_clear" {
				markTaskRunning(t, ctx, id)
				post := func(fn http.HandlerFunc, body any, status int) {
					t.Helper()
					req := newDaemonTokenRequest("POST", "/", body, testWorkspaceID, daemonID)
					testutil.Call(t, fn, testutil.WithURLParams(req, "taskId", id)).Want(status)
				}
				post(testHandler.ReportTaskMessages, map[string]any{"messages": []any{
					map[string]any{"seq": 1, "type": "text", "content": "never deliver"},
				}}, http.StatusOK)
				post(testHandler.CreateTaskElicitation, map[string]string{}, http.StatusForbidden)
			}
			switch outcome {
			case "complete":
				task, err := testHandler.TaskService.CompleteTask(ctx, task.ID, completeResult(t, "never deliver"), "", "", "", false, "", "")
				if err != nil || string(task.Result) != "{}" {
					t.Fatalf("review retained a completion or failed: %v", err)
				}
			case "fail":
				task, err := testHandler.TaskService.FailTask(ctx, task.ID, "never deliver", "", "", "", "runtime_offline", false, "", "")
				if err != nil || task.Error.Valid {
					t.Fatalf("review retained an error or failed: %v", err)
				}
			case "cancel":
				if _, err := testHandler.TaskService.CancelTask(ctx, task.ID); err != nil {
					t.Fatal(err)
				}
				after, err := testHandler.TaskService.FailTask(ctx, task.ID, "never deliver", "", "", "", "cleanup_unconfirmed", false, "", "")
				if err != nil || after.Error.Valid {
					t.Fatalf("late cleanup failure exposed error: %v", err)
				}
			case "queued_cancel":
				result, err := testHandler.TaskService.CancelTaskWithResult(ctx, task.ID, service.CancelTaskOptions{
					QueuedOnly: true, ExpectedChatSession: task.ChatSessionID, QueueAction: "remove",
				})
				if err != nil || result.Task.Status != "cancelled" || result.CancelledChatMessage != nil {
					t.Fatalf("queued review not silently removed: %v", err)
				}
			case "queued_clear":
				if _, err := testHandler.TaskService.CancelQueuedChatTasks(ctx, task.ChatSessionID, task.AgentID); err != nil {
					t.Fatal(err)
				}
				current, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(head))
				if err != nil || current.Status != "running" {
					t.Fatalf("clear did not preserve current turn: %v", err)
				}
				review, err := testHandler.Queries.GetAgentTask(ctx, task.ID)
				if err != nil || review.Status != "cancelled" {
					t.Fatalf("clear did not cancel queued review: %v", err)
				}
			}
			var exposed bool
			dbfx.QueryRow(t, `SELECT EXISTS(SELECT 1 FROM chat_message WHERE task_id=$1)
				OR EXISTS(SELECT 1 FROM task_message WHERE task_id=$1)
				OR EXISTS(SELECT 1 FROM agent_task_queue WHERE parent_task_id=$1)`, id).Scan(&exposed)
			if exposed {
				t.Fatal("review left a message or retry child")
			}
		})
	}
}
