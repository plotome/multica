package handler

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const quotaTestError = "You've hit your 5-hour limit \u00b7 resets 10:20am (UTC)"

func failOnQuota(t *testing.T, ctx context.Context, taskID string, resetsIn time.Duration) time.Time {
	t.Helper()
	resetsAt := time.Now().Add(resetsIn).Truncate(time.Second)
	if _, _, err := testHandler.TaskService.FailTaskWithTransition(ctx, parseUUID(taskID), protocol.TaskFailRequest{
		Error: quotaTestError, FailureReason: "agent_error.provider_quota_limit",
		SessionID: "quota-session", WorkDir: "/tmp/quota-workdir", QuotaResetsAt: &resetsAt,
	}); err != nil {
		t.Fatalf("FailTaskWithTransition: %v", err)
	}
	return resetsAt
}

// quotaRetryOf returns the attempt that continues taskID, or nil.
func quotaRetryOf(t *testing.T, ctx context.Context, taskID string) *db.AgentTaskQueue {
	t.Helper()
	var id string
	if err := testPool.QueryRow(ctx, `SELECT COALESCE(max(id::text), '') FROM agent_task_queue WHERE retry_of_task_id = $1`, taskID).Scan(&id); err != nil {
		t.Fatalf("find retry: %v", err)
	}
	if id == "" {
		return nil
	}
	task, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(id))
	if err != nil {
		t.Fatalf("load retry: %v", err)
	}
	return &task
}

func quotaIssueTask(t *testing.T, name string, maxAttempts int) (issueID, runtimeID, taskID string) {
	t.Helper()
	runtimeID = dbfx.Runtime(t, name+"-runtime")
	agentID := dbfx.Agent(t, name+"-agent", runtimeID)
	issueID = dbfx.Issue(t, name, testutil.Cols{"assignee_type": "agent", "assignee_id": agentID})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), testutil.DeleteTasksWhere(`issue_id = $1`), issueID)
	})
	taskID = dbfx.Task(t, agentID, testutil.Cols{
		"issue_id": issueID, "runtime_id": runtimeID, "status": "running", "attempt": 1, "max_attempts": maxAttempts,
	})
	return issueID, runtimeID, taskID
}

func TestQuotaFailureContinuesIssueRunAfterReset(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	issueID, runtimeID, taskID := quotaIssueTask(t, "quota-continues", 2)
	failedID := ""

	// Work can outlast several windows, so each one defers the run again even
	// though that passes the default budget of two attempts.
	for window := 1; window <= 3; window++ {
		resetsAt := failOnQuota(t, ctx, taskID, 2*time.Hour)
		retry := quotaRetryOf(t, ctx, taskID)
		if retry == nil {
			t.Fatalf("window %d: no retry was created", window)
		}
		if retry.Status != "deferred" || !retry.FireAt.Time.Equal(resetsAt) {
			t.Fatalf("window %d: retry = %s at %v, want deferred until %v", window, retry.Status, retry.FireAt.Time, resetsAt)
		}
		if retry.SessionID.String != "quota-session" || retry.WorkDir.String != "/tmp/quota-workdir" || retry.ForceFreshSession {
			t.Fatalf("window %d: retry does not resume the interrupted session: %q %q", window, retry.SessionID.String, retry.WorkDir.String)
		}
		if retry.MaxAttempts <= retry.Attempt {
			t.Fatalf("window %d: attempt %d of %d leaves no budget for other failures", window, retry.Attempt, retry.MaxAttempts)
		}
		failedID, taskID = taskID, uuidToString(retry.ID)
		if window < 3 {
			markTaskRunning(t, ctx, taskID)
		}
	}

	// Once the limit resets, the daemon claims the retry and learns which
	// attempt it continues.
	if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET fire_at = now() - interval '1 second' WHERE id = $1`, taskID); err != nil {
		t.Fatal(err)
	}
	_, claimed, body := claimTaskForTest(t, runtimeID)
	if claimed == nil || claimed.ID != taskID || claimed.ParentTaskID == nil || *claimed.ParentTaskID != failedID {
		t.Fatalf("claim after the reset = %s, want %s continuing %s", body, taskID, failedID)
	}

	var comments int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM comment WHERE issue_id = $1 AND content LIKE '%continues automatically%'`, issueID).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if comments != 3 {
		t.Fatalf("issue has %d comments about the wait, want one per window", comments)
	}
}

func TestQuotaFailureThatCannotWaitStaysFailed(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		maxAttempts int
		resetsIn    time.Duration
	}{
		{"quota-weekly", 2, 70 * time.Hour},
		{"quota-retry-disabled", 1, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issueID, _, taskID := quotaIssueTask(t, tc.name, tc.maxAttempts)
			failOnQuota(t, ctx, taskID, tc.resetsIn)
			if retry := quotaRetryOf(t, ctx, taskID); retry != nil {
				t.Fatalf("unexpected retry %s", uuidToString(retry.ID))
			}
			var content string
			if err := testPool.QueryRow(ctx, `SELECT content FROM comment WHERE issue_id = $1`, issueID).Scan(&content); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(content, "5-hour limit") || strings.Contains(content, "automatically") {
				t.Fatalf("failure comment = %q", content)
			}
		})
	}
}

func TestChatMessageEndsQuotaWait(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	_, sessionID, runtimeID, _ := setupDirectChatSession(t, ctx, "quota wait")
	var agentID string
	if err := testPool.QueryRow(ctx, `SELECT agent_id::text FROM chat_session WHERE id = $1`, sessionID).Scan(&agentID); err != nil {
		t.Fatal(err)
	}
	first := sendDirectChat(t, ctx, agentID, sessionID, "first")
	markTaskRunning(t, ctx, first)
	failOnQuota(t, ctx, first, 2*time.Hour)

	retry := quotaRetryOf(t, ctx, first)
	if retry == nil || retry.Status != "deferred" {
		t.Fatalf("chat retry = %+v, want deferred", retry)
	}
	req := withURLParam(newRequest("GET", "/api/chat/sessions/"+sessionID+"/pending-task", nil), "sessionId", sessionID)
	rec := httptest.NewRecorder()
	testHandler.GetPendingChatTask(rec, chatPendingCtxAs(t, req, testUserID))
	var pending PendingChatTaskResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &pending); err != nil {
		t.Fatalf("decode pending task: %v: %s", err, rec.Body.String())
	}
	if at, err := time.Parse(time.RFC3339, pending.RetryAt); pending.Status != "deferred" || err != nil || !at.Equal(retry.FireAt.Time) {
		t.Fatalf("pending task = %s retrying at %q, want %v", pending.Status, pending.RetryAt, retry.FireAt.Time)
	}
	if rows := assistantRows(t, ctx, sessionID); len(rows) != 0 {
		t.Fatalf("chat shows %d failure messages while its retry is pending", len(rows))
	}
	if err := testHandler.TaskService.PromoteDueDeferredTasksForRuntime(ctx, parseUUID(runtimeID)); err != nil {
		t.Fatal(err)
	}
	if got := quotaRetryOf(t, ctx, first); got.Status != "deferred" {
		t.Fatalf("retry started before the reset: %s", got.Status)
	}

	second := sendDirectChat(t, ctx, agentID, sessionID, "try now")
	if err := testHandler.TaskService.PromoteDueDeferredTasksForRuntime(ctx, parseUUID(runtimeID)); err != nil {
		t.Fatal(err)
	}
	retry = quotaRetryOf(t, ctx, first)
	next, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(second))
	if err != nil {
		t.Fatal(err)
	}
	if retry.Status != "queued" || retry.Priority <= next.Priority {
		t.Fatalf("retry = %s priority %d, new message priority %d; want the retry queued first", retry.Status, retry.Priority, next.Priority)
	}
}

func TestQuotaFailureFromOlderDaemonContinues(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	_, _, taskID := quotaIssueTask(t, "quota-older-daemon", 2)
	before := time.Now()
	if _, _, err := testHandler.TaskService.FailTaskWithTransition(ctx, parseUUID(taskID), protocol.TaskFailRequest{
		Error: "Individual quota reached. Resets in 1h43m0s.", FailureReason: "agent_error.provider_quota_limit",
		SessionID: "quota-session", WorkDir: "/tmp/quota-workdir",
	}); err != nil {
		t.Fatalf("FailTaskWithTransition: %v", err)
	}
	retry := quotaRetryOf(t, ctx, taskID)
	if retry == nil || retry.Status != "deferred" {
		t.Fatalf("retry = %+v, want deferred", retry)
	}
	if wait := retry.FireAt.Time.Sub(before); wait < 104*time.Minute-time.Second || wait > 105*time.Minute {
		t.Fatalf("retry waits %v, want the reset the message names", wait)
	}
}
