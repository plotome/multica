package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestUpdateComment_RequeuesDelegatedFailureRecoverySurvivor(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	runtimeID := createClaimReclaimRuntime(t, ctx, "delegated recovery cancellation runtime")
	coordinatorID, sourceIssueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "delegated recovery coordinator")
	if _, err := testPool.Exec(ctx, `
		UPDATE issue SET assignee_type = 'agent', assignee_id = $2 WHERE id = $1`, sourceIssueID, coordinatorID); err != nil {
		t.Fatalf("assign source issue: %v", err)
	}

	var workerID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent (
			workspace_id, name, description, runtime_mode, runtime_config,
			runtime_id, visibility, max_concurrent_tasks, owner_id
		)
		VALUES ($1, 'delegated recovery worker', '', 'cloud', '{}'::jsonb, $2, 'private', 1, $3)
		RETURNING id`, testWorkspaceID, runtimeID, testUserID).Scan(&workerID); err != nil {
		t.Fatalf("create worker agent: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, testutil.DeleteAgentByID, workerID) })

	var workerIssueID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_id, creator_type, number, position)
		VALUES (
			$1, 'delegated recovery worker issue', 'in_progress', 'none', $2, 'member',
			(SELECT COALESCE(MAX(number), 82649) + 1 FROM issue WHERE workspace_id = $1),
			0
		)
		RETURNING id`, testWorkspaceID, testUserID).Scan(&workerIssueID); err != nil {
		t.Fatalf("create worker issue: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, testutil.DeleteIssueByID, workerIssueID) })

	var sourceTaskID, failedTaskID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority,
			originator_user_id, accountable_user_id, originator_source
		)
		VALUES ($1, $2, $3, 'completed', 0, $4, $4, 'direct_human')
		RETURNING id`, coordinatorID, runtimeID, sourceIssueID, testUserID).Scan(&sourceTaskID); err != nil {
		t.Fatalf("create source task: %v", err)
	}
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority,
			originator_user_id, accountable_user_id, originator_source,
			delegated_from_task_id, trigger_evidence_kind, failure_reason, error, completed_at
		)
		VALUES ($1, $2, $3, 'failed', 0, $4, $4, 'delegation', $5, 'comment',
		        'agent_error.process_failure', 'worker exited', now())
		RETURNING id`, workerID, runtimeID, workerIssueID, testUserID, sourceTaskID).Scan(&failedTaskID); err != nil {
		t.Fatalf("create failed delegated task: %v", err)
	}

	var humanCommentID, recoveryCommentID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type, created_at)
		VALUES ($1, $2, 'member', $3, 'original instruction', 'comment', now() - interval '1 second')
		RETURNING id`, sourceIssueID, testWorkspaceID, testUserID).Scan(&humanCommentID); err != nil {
		t.Fatalf("create human comment: %v", err)
	}
	if err := testPool.QueryRow(ctx, `
		INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type, source_task_id)
		VALUES ($1, $2, 'system', $3, 'resume delegated coordination', 'progress_update', $4)
		RETURNING id`, sourceIssueID, testWorkspaceID, testUserID, failedTaskID).Scan(&recoveryCommentID); err != nil {
		t.Fatalf("create recovery comment: %v", err)
	}

	var cancelledTaskID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority, trigger_comment_id,
			coalesced_comment_ids, delivered_comment_ids, originator_user_id,
			accountable_user_id, originator_source
		)
		VALUES ($1, $2, $3, 'queued', 0, $4, ARRAY[$5::uuid], '{}', $6, $6, 'direct_human')
		RETURNING id`, coordinatorID, runtimeID, sourceIssueID, recoveryCommentID, humanCommentID, testUserID).Scan(&cancelledTaskID); err != nil {
		t.Fatalf("create queued coordinator batch: %v", err)
	}
	w := httptest.NewRecorder()
	req := newRequest(http.MethodPut, "/api/comments/"+humanCommentID, map[string]any{
		"content": "edited instruction",
	})
	req = withURLParam(req, "commentId", humanCommentID)
	testHandler.UpdateComment(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("UpdateComment: got %d: %s", w.Code, w.Body.String())
	}

	var cancelledStatus string
	if err := testPool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, cancelledTaskID).Scan(&cancelledStatus); err != nil {
		t.Fatalf("read cancelled task: %v", err)
	}
	if cancelledStatus != "cancelled" {
		t.Fatalf("original batch status = %q, want cancelled", cancelledStatus)
	}
	var activeTasks int
	var recoveryCovered bool
	if err := testPool.QueryRow(ctx, `
		SELECT count(*), COALESCE(bool_or(trigger_comment_id = $3::uuid OR $3::uuid = ANY(coalesced_comment_ids)), false)
		FROM agent_task_queue
		WHERE agent_id = $1 AND issue_id = $2
		  AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')`, coordinatorID, sourceIssueID, recoveryCommentID).
		Scan(&activeTasks, &recoveryCovered); err != nil {
		t.Fatalf("read rebuilt coordinator task: %v", err)
	}
	// Rebuilding an old cross-thread batch preserves both independent runs.
	if activeTasks != 2 || !recoveryCovered {
		t.Fatalf("rebuilt active tasks/recovery coverage = %d/%v, want 2/true", activeTasks, recoveryCovered)
	}
}

func TestDelegatedFailureRecoveryClaimDynamicPromptAndListFiltering(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	runtimeID := createClaimReclaimRuntime(t, ctx, "delegated failure claim runtime")
	coordinatorID, sourceIssueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "Xeon Coord")

	var workerID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent (
			workspace_id, name, description, runtime_mode, runtime_config,
			runtime_id, visibility, max_concurrent_tasks, owner_id
		)
		VALUES ($1, 'Lambda Worker', '', 'cloud', '{}'::jsonb, $2, 'private', 1, $3)
		RETURNING id`, testWorkspaceID, runtimeID, testUserID).Scan(&workerID); err != nil {
		t.Fatalf("create worker agent: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, testutil.DeleteAgentByID, workerID) })

	var rootCommentID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type)
		VALUES ($1, $2, 'agent', $3, '@Lambda please handle Phase 1', 'comment')
		RETURNING id`, sourceIssueID, testWorkspaceID, coordinatorID).Scan(&rootCommentID); err != nil {
		t.Fatalf("create delegation comment: %v", err)
	}

	var sourceTaskID, failedTaskID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority,
			originator_user_id, accountable_user_id, originator_source
		)
		VALUES ($1, $2, $3, 'completed', 0, $4, $4, 'direct_human')
		RETURNING id`, coordinatorID, runtimeID, sourceIssueID, testUserID).Scan(&sourceTaskID); err != nil {
		t.Fatalf("create source task: %v", err)
	}
	secret := "sk-" + strings.Repeat("b", 24)
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority, trigger_comment_id,
			originator_user_id, accountable_user_id, originator_source,
			delegated_from_task_id, trigger_evidence_kind, failure_reason, error, completed_at
		)
		VALUES ($1, $2, $3, 'failed', 0, $4, $5, $5, 'delegation', $6, 'comment',
		        'agent_error.unknown', $7, now())
		RETURNING id`, workerID, runtimeID, sourceIssueID, rootCommentID, testUserID, sourceTaskID,
		"NOT_FOUND (code 404): entity missing "+secret+"; agy stderr: trace").Scan(&failedTaskID); err != nil {
		t.Fatalf("create failed same-issue delegated task: %v", err)
	}

	var recoveryCommentID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type, parent_id, source_task_id)
		VALUES ($1, $2, 'system', '00000000-0000-0000-0000-000000000000',
		        'Lambda Worker''s delegated run failed; Xeon Coord was notified to resume.',
		        'progress_update', $3, $4)
		RETURNING id`, sourceIssueID, testWorkspaceID, rootCommentID, failedTaskID).Scan(&recoveryCommentID); err != nil {
		t.Fatalf("create recovery comment: %v", err)
	}

	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority, trigger_comment_id,
			originator_user_id, accountable_user_id, originator_source,
			delegated_from_task_id, trigger_evidence_kind, trigger_evidence_ref_id
		)
		VALUES ($1, $2, $3, 'queued', 0, $4, $5, $5, 'delegation', $6, 'delegated_failure', $6)`,
		coordinatorID, runtimeID, sourceIssueID, recoveryCommentID, testUserID, failedTaskID); err != nil {
		t.Fatalf("create recovery task: %v", err)
	}

	// 1. ListComments omits childless recovery signals (CLI parity).
	listW := httptest.NewRecorder()
	listReq := newRequest(http.MethodGet, "/api/issues/"+sourceIssueID+"/comments", nil)
	listReq = withURLParam(listReq, "id", sourceIssueID)
	testHandler.ListComments(listW, listReq)
	if listW.Code != http.StatusOK {
		t.Fatalf("ListComments: got %d: %s", listW.Code, listW.Body.String())
	}
	var listed []CommentResponse
	if err := json.Unmarshal(listW.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode ListComments: %v", err)
	}
	for _, c := range listed {
		if c.ID == recoveryCommentID {
			t.Fatalf("ListComments included childless recovery outbox row %s", recoveryCommentID)
		}
	}

	// 2. ClaimTaskByRuntime builds the full LLM recovery prompt dynamically and
	// sets TriggerReplyOverride + TriggerReplyParentID to the original thread.
	claimW := httptest.NewRecorder()
	claimReq := newRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/claim", nil)
	claimReq = withURLParam(claimReq, "runtimeId", runtimeID)
	testHandler.ClaimTaskByRuntime(claimW, claimReq)
	if claimW.Code != http.StatusOK {
		t.Fatalf("ClaimTaskByRuntime: got %d: %s", claimW.Code, claimW.Body.String())
	}
	var claimed struct {
		Task AgentTaskResponse `json:"task"`
	}
	if err := json.Unmarshal(claimW.Body.Bytes(), &claimed); err != nil {
		t.Fatalf("decode ClaimTaskByRuntime: %v", err)
	}
	if !claimed.Task.TriggerReplyOverride || claimed.Task.TriggerReplyParentID != rootCommentID {
		t.Fatalf("claim reply routing = override:%v parent:%q, want true/%q",
			claimed.Task.TriggerReplyOverride, claimed.Task.TriggerReplyParentID, rootCommentID)
	}
	if claimed.Task.TriggerThreadID != rootCommentID {
		t.Fatalf("claim trigger_thread_id = %q, want %q", claimed.Task.TriggerThreadID, rootCommentID)
	}
	if !strings.Contains(claimed.Task.TriggerCommentContent, "Resume coordination:") ||
		!strings.Contains(claimed.Task.TriggerCommentContent, failedTaskID) ||
		!strings.Contains(claimed.Task.TriggerCommentContent, "[REDACTED API KEY]") ||
		strings.Contains(claimed.Task.TriggerCommentContent, secret) {
		t.Fatalf("claim dynamic recovery prompt unexpected: %q", claimed.Task.TriggerCommentContent)
	}
}

type delegatedRecoveryFixture struct {
	RuntimeID, CoordinatorID, IssueID, ChildIssueID string
	SourceTaskID, SignalID, RecoveryTaskID          string
}

// newDelegatedRecoveryFixture queues the coordinator's recovery run for work it
// delegated on a child issue. The second result is the comment the signal hangs
// under, empty unless threaded.
func newDelegatedRecoveryFixture(t *testing.T, threaded bool) (delegatedRecoveryFixture, string) {
	t.Helper()
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	var fx delegatedRecoveryFixture
	fx.RuntimeID = createClaimReclaimRuntime(t, ctx, "recovery recheck runtime")
	fx.CoordinatorID, fx.IssueID = createClaimReclaimAgentAndIssue(t, ctx, fx.RuntimeID, "recovery recheck coordinator")
	_, fx.ChildIssueID = createClaimReclaimAgentAndIssue(t, ctx, fx.RuntimeID, "recovery recheck worker")

	var threadID string
	var parent any
	if threaded {
		dbfx.QueryRow(t, `
			INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type)
			VALUES ($1, $2, 'member', $3, 'please run phase 1', 'comment') RETURNING id`,
			fx.IssueID, testWorkspaceID, testUserID).Scan(&threadID)
		parent = threadID
	}
	dbfx.QueryRow(t, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority,
			originator_user_id, accountable_user_id, originator_source)
		VALUES ($1, $2, $3, 'completed', 0, $4, $4, 'direct_human') RETURNING id`,
		fx.CoordinatorID, fx.RuntimeID, fx.IssueID, testUserID).Scan(&fx.SourceTaskID)
	failedID := fx.delegate(t, "failed", "10 minutes")
	dbfx.QueryRow(t, `
		INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type, parent_id, source_task_id)
		VALUES ($1, $2, 'system', '00000000-0000-0000-0000-000000000000', 'delegated run failed',
		        'progress_update', $3, $4) RETURNING id`,
		fx.IssueID, testWorkspaceID, parent, failedID).Scan(&fx.SignalID)
	dbfx.QueryRow(t, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority, trigger_comment_id,
			originator_user_id, accountable_user_id, originator_source,
			delegated_from_task_id, trigger_evidence_kind, trigger_evidence_ref_id)
		VALUES ($1, $2, $3, 'queued', 0, $4, $5, $5, 'delegation', $6, 'delegated_failure', $6) RETURNING id`,
		fx.CoordinatorID, fx.RuntimeID, fx.IssueID, fx.SignalID, testUserID, failedID).Scan(&fx.RecoveryTaskID)
	return fx, threadID
}

// delegate records a run the coordinator's source run handed to the child issue.
func (fx delegatedRecoveryFixture) delegate(t *testing.T, status, age string) string {
	t.Helper()
	var id string
	dbfx.QueryRow(t, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority,
			originator_user_id, accountable_user_id, originator_source,
			delegated_from_task_id, trigger_evidence_kind, created_at, completed_at)
		VALUES ($1, $2, $3, $4, 0, $5, $5, 'delegation', $6, 'assignment',
		        now() - $7::interval, now()) RETURNING id`,
		fx.CoordinatorID, fx.RuntimeID, fx.ChildIssueID, status, testUserID, fx.SourceTaskID, age).Scan(&id)
	return id
}

func TestDelegatedFailureRecoveryClaimRechecksChildIssue(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(*testing.T, delegatedRecoveryFixture)
		cancel  bool
	}{
		{"failure still open", func(*testing.T, delegatedRecoveryFixture) {}, false},
		{"child issue closed", func(t *testing.T, fx delegatedRecoveryFixture) {
			dbfx.Exec(t, `UPDATE issue SET status = 'cancelled' WHERE id = $1`, fx.ChildIssueID)
		}, true},
		{"later handoff completed", func(t *testing.T, fx delegatedRecoveryFixture) {
			fx.delegate(t, "completed", "5 minutes")
		}, true},
		{"later handoff failed too", func(t *testing.T, fx delegatedRecoveryFixture) {
			fx.delegate(t, "completed", "5 minutes")
			fx.delegate(t, "failed", "1 minute")
		}, false},
		{"earlier handoff completed", func(t *testing.T, fx delegatedRecoveryFixture) {
			fx.delegate(t, "completed", "20 minutes")
		}, false},
		{"a person's comment is merged in", func(t *testing.T, fx delegatedRecoveryFixture) {
			dbfx.Exec(t, `UPDATE issue SET status = 'cancelled' WHERE id = $1`, fx.ChildIssueID)
			var commentID string
			dbfx.QueryRow(t, `
				INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type)
				VALUES ($1, $2, 'member', $3, 'also do this', 'comment') RETURNING id`,
				fx.IssueID, testWorkspaceID, testUserID).Scan(&commentID)
			dbfx.Exec(t, `UPDATE agent_task_queue SET coalesced_comment_ids = ARRAY[$2::uuid] WHERE id = $1`,
				fx.RecoveryTaskID, commentID)
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx, _ := newDelegatedRecoveryFixture(t, false)
			tc.arrange(t, fx)

			w := httptest.NewRecorder()
			req := newRequest(http.MethodPost, "/api/daemon/runtimes/"+fx.RuntimeID+"/claim", nil)
			testHandler.ClaimTaskByRuntime(w, withURLParam(req, "runtimeId", fx.RuntimeID))

			var status string
			var settled bool
			dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id = $1`, fx.RecoveryTaskID).Scan(&status)
			dbfx.QueryRow(t, `SELECT recovery_settled_at IS NOT NULL FROM comment WHERE id = $1`, fx.SignalID).Scan(&settled)
			if cancelled := status == "cancelled"; cancelled != tc.cancel || settled != tc.cancel {
				t.Fatalf("status = %q, settled = %v, want cancelled and settled = %v (claim %d: %s)",
					status, settled, tc.cancel, w.Code, w.Body.String())
			}
		})
	}
}

// The claim tells a recovery run to answer in the signal's own thread, or at top
// level when the signal has none, so the server has to accept exactly that.
func TestDelegatedFailureRecoveryReplyRouteIsAccepted(t *testing.T) {
	post := func(t *testing.T, fx delegatedRecoveryFixture, parentID string) int {
		t.Helper()
		body := map[string]any{"content": "coordination result"}
		if parentID != "" {
			body["parent_id"] = parentID
		}
		w := httptest.NewRecorder()
		req := withURLParam(newRequest(http.MethodPost, "/api/issues/"+fx.IssueID+"/comments", body), "id", fx.IssueID)
		req.Header.Set("X-Agent-ID", fx.CoordinatorID)
		req.Header.Set("X-Task-ID", fx.RecoveryTaskID)
		testHandler.CreateComment(w, req)
		return w.Code
	}
	for name, threaded := range map[string]bool{"signal at top level": false, "signal in a thread": true} {
		t.Run(name, func(t *testing.T) {
			fx, threadID := newDelegatedRecoveryFixture(t, threaded)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1`, fx.RecoveryTaskID)
			var foreignID string
			dbfx.QueryRow(t, `
				INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type)
				VALUES ($1, $2, 'member', $3, 'another thread', 'comment') RETURNING id`,
				fx.IssueID, testWorkspaceID, testUserID).Scan(&foreignID)

			if code := post(t, fx, foreignID); code != http.StatusConflict {
				t.Errorf("reply under another thread = %d, want 409", code)
			}
			if threaded {
				if code := post(t, fx, ""); code != http.StatusConflict {
					t.Errorf("top-level reply to a threaded signal = %d, want 409", code)
				}
			}
			if code := post(t, fx, threadID); code != http.StatusCreated {
				t.Errorf("reply where the claim routes it = %d, want 201", code)
			}
		})
	}
}
