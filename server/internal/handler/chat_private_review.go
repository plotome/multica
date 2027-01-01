package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/privatechat"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func validPrivateTaskID(id string) bool {
	u := parseUUIDOrInvalid(id)
	return u.Valid && u.Bytes != [16]byte{} && u.String() == id
}

func reviewRuntime(b privatechat.Binding, a db.Agent, rt db.AgentRuntime) bool {
	return a.ID == b.Agent && a.OwnerID == b.Owner && a.WorkspaceID == b.Workspace && !a.ArchivedAt.Valid &&
		a.RuntimeID.Valid && a.RuntimeID == rt.ID && rt.OwnerID == b.Owner && rt.WorkspaceID == b.Workspace &&
		rt.RuntimeMode == "local" && rt.Provider == "codex" && !rt.ProfileID.Valid &&
		rt.DaemonID.Valid && rt.DaemonID.String != "" && rt.Status == "online" && rt.LastSeenAt.Valid &&
		time.Since(rt.LastSeenAt.Time) < service.RuntimeHeartbeatStaleSeconds*time.Second &&
		runtimeHasCapability(rt.Metadata, protocol.DaemonCapabilityPrivateReviewV1)
}

// Recompute on every ordinary replay. The receipt is immutable; availability isn't.
func privateReviewReady(ctx context.Context, q *db.Queries, b privatechat.Binding) bool {
	a, err := q.GetAgent(ctx, b.Agent)
	if err != nil {
		return false
	}
	rt, err := q.GetAgentRuntime(ctx, a.RuntimeID)
	return err == nil && reviewRuntime(b, a, rt)
}

// The caller holds the same session lock as regular sends. Silent completion
// deletes the hidden wake input in the completion transaction. Require both
// that absence and the durable result, never infer silence from missing text alone.
func acceptPrivateReview(ctx context.Context, tx pgx.Tx, q *db.Queries, b privatechat.Binding, id pgtype.UUID) error {
	busy, err := q.HasActiveChatTaskForSession(ctx, b.Session())
	if err != nil || busy {
		return pgx.ErrNoRows
	}
	a, err := q.GetAgent(ctx, b.Agent)
	if err != nil {
		return err
	}
	// Match the delivery lock order. The runtime lock permits the KEY SHARE
	// taken by ordinary task enqueues while they hold the agent row.
	rt, err := q.LockAgentRuntimeForClaimDelivery(ctx, a.RuntimeID)
	if err != nil {
		return err
	}
	a, err = q.GetAgentForClaimUpdate(ctx, b.Agent)
	if err != nil || !reviewRuntime(b, a, rt) {
		return pgx.ErrNoRows
	}
	var result []byte
	err = tx.QueryRow(ctx, `SELECT t.result FROM agent_task_queue t JOIN chat_session s ON s.id=t.chat_session_id
 WHERE s.id=$3 AND s.workspace_id=$1 AND `+privateTaskSQL+` AND t.id=$4 AND t.runtime_id=$5
 AND `+silentOriginalSQL+`
 AND NOT EXISTS (SELECT 1 FROM agent_task_queue later WHERE later.chat_session_id=s.id
    AND later.id<>t.id AND (later.created_at>=t.created_at OR later.id>t.id))`,
		b.Workspace, b.Owner, b.Session(), id, rt.ID).Scan(&result)
	var payload *protocol.TaskCompletedPayload
	if err != nil || json.Unmarshal(result, &payload) != nil || payload == nil ||
		(strings.TrimSpace(payload.Output) != "" && strings.TrimSpace(payload.Output) != "MULTICA_PRIVATE_SILENT") {
		return pgx.ErrNoRows
	}
	return nil
}

const silentOriginalSQL = `t.status='completed' AND t.completed_at IS NOT NULL
 AND t.chat_input_task_id=t.id AND t.parent_task_id IS NULL
 AND t.context->>'private_wake'='true' AND t.context->'private_review_of' IS NULL
 AND NOT EXISTS (SELECT 1 FROM chat_message m WHERE m.task_id=t.id)
 AND NOT EXISTS (SELECT 1 FROM attachment att WHERE att.task_id=t.id)`

// The grant and identity use the same input proof. A context field alone
// cannot vouch for a continuation. Both immutable receipts must agree.
const verifiedPrivateInputSQL = `(
 (t.context->'private_review_of' IS NULL AND ` + trustedBatchSQL + `)
 OR (t.context->>'private_wake'='true' AND t.chat_input_task_id=t.id AND t.parent_task_id IS NULL
 AND (SELECT count(*)=1 AND bool_and(i.message_kind='wakeup' AND NOT i.channel_ingested
      AND i.wakeup_id IS NULL AND i.quoted_message_id IS NULL AND i.content=$7)
    FROM chat_message i WHERE i.chat_session_id=s.id AND i.role='user' AND i.task_id=t.id)
 AND EXISTS(SELECT 1 FROM chat_submission_receipt c
   JOIN chat_submission_receipt r USING(chat_session_id,workspace_id,initiator_user_id,actor_id,submission_id,request_fingerprint)
   JOIN agent_task_queue orig ON orig.id=(r.response->>'task_id')::uuid
   WHERE c.actor_type='private_review' AND r.actor_type='private_wake'
   AND c.chat_session_id=s.id AND c.workspace_id=$1 AND c.initiator_user_id=$2 AND c.actor_id=s.agent_id
   AND c.response->>'session_id'=s.id::text AND r.response->>'session_id'=s.id::text
   AND c.response->>'task_id'=t.id::text AND c.response->>'review_of'=orig.id::text
   AND t.context->>'private_review_of'=orig.id::text AND orig.chat_session_id=s.id
   AND orig.agent_id=t.agent_id AND orig.runtime_id=t.runtime_id AND orig.status='completed'
   AND orig.initiator_user_id=$2 AND orig.originator_user_id=$2 AND orig.chat_input_task_id=orig.id
   AND orig.context->>'private_wake'='true' AND orig.context->'private_review_of' IS NULL)))`

// CheckClaim already verifies membership, invocation, session and instruction.
// Require live negotiation as well as registration, even after daemon rollback.
func (h *Handler) privateReviewClaim(r *http.Request, task db.AgentTaskQueue, rt db.AgentRuntime) bool {
	if !task.ChatSessionID.Valid || task.ChatSessionID.Bytes[6]>>4 != 8 ||
		!requestHasClientCapability(r, protocol.DaemonCapabilityPrivateReviewV1) {
		return false
	}
	b, on := privatechat.Load()
	if !on || task.ChatSessionID != b.Session() || task.RuntimeID != rt.ID {
		return false
	}
	a, err := h.Queries.GetAgent(r.Context(), b.Agent)
	if err != nil || !reviewRuntime(b, a, rt) {
		return false
	}
	var ok bool
	err = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM chat_session s JOIN agent_task_queue t ON t.chat_session_id=s.id
 WHERE `+privateSessionSQL+` AND s.id=$3 AND s.agent_id=$4 AND s.status='active' AND s.project_id IS NULL
 AND t.id=$5 AND t.runtime_id=$6 AND `+privateTaskSQL+` AND `+verifiedPrivateInputSQL+`)`,
		b.Workspace, b.Owner, b.Session(), b.Agent, task.ID, rt.ID, b.Instruction).Scan(&ok)
	return err == nil && ok
}
