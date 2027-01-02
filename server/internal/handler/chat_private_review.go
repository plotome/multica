package handler

import (
	"context"
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/middleware"
	"io"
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

// Keep diagnostics separate from immutable acceptance receipts and task output.
// A task ID is the key here, not a reviewer identifier.
func readReviewTrace(ctx context.Context, q *db.Queries, b privatechat.Binding, id pgtype.UUID) string {
	row, err := q.GetChatSubmissionReceipt(ctx, db.GetChatSubmissionReceiptParams{ChatSessionID: b.Session(), WorkspaceID: b.Workspace, InitiatorUserID: b.Owner, ActorID: b.Agent, ActorType: "private_trace", SubmissionID: id})
	var stage string
	if err != nil || json.Unmarshal(row.Response, &stage) != nil || !validReviewStage(stage) {
		return ""
	}
	return stage
}

func validReviewStage(stage string) bool {
	switch stage {
	case "none", "started", "returned", "failed":
		return true
	}
	return false
}

// Daemons also run under the owner's PAT. Require both normal daemon
// authorization and the live delivery row ID from the private claim. The
// latter is never injected into the agent or saved in the diagnostic.
func (h *Handler) ReportPrivateReviewTrace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	b, on := privatechat.Load()
	machine := middleware.DaemonWorkspaceIDFromContext(ctx) == b.Workspace.String() && middleware.DaemonTokenOwnerIDFromContext(ctx) == b.Owner.String()
	ownerDaemon := middleware.DaemonAuthPathFromContext(ctx) == middleware.DaemonAuthPathPAT && requestUserID(r) == b.Owner.String()
	if !on || (!machine && !ownerDaemon) || !requestHasClientCapability(r, protocol.DaemonCapabilityPrivateRepairV2) {
		privateDenied(w)
		return
	}
	var req struct {
		Stage string `json:"stage"`
		Claim string `json:"claim"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF || !validReviewStage(req.Stage) || !validPrivateTaskID(req.Claim) {
		writeError(w, 400, "invalid stage")
		return
	}
	task, _, ok := h.requireDaemonTaskAccessWithWorkspace(w, r, chi.URLParam(r, "taskId"))
	if !ok {
		return
	}
	rt, err := h.Queries.GetAgentRuntime(ctx, task.RuntimeID)
	if err != nil || !repairRuntime(rt) || (machine && rt.DaemonID.String != middleware.DaemonIDFromContext(ctx)) || task.Status != "running" || !privatechat.IsWake(task.Context) || !h.privateReviewClaim(r, task, rt) {
		privateDenied(w)
		return
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		privateDenied(w)
		return
	}
	defer tx.Rollback(ctx)
	if _, err = h.Queries.WithTx(tx).LockChatSessionForEnqueue(ctx, b.Session()); err != nil {
		privateDenied(w)
		return
	}
	tag, err := tx.Exec(ctx, `INSERT INTO chat_submission_receipt
 (chat_session_id,workspace_id,initiator_user_id,actor_type,actor_id,submission_id,request_fingerprint,response)
 SELECT $1,$2,$3,'private_trace',$4,$5,''::bytea,to_jsonb($6::text)
 WHERE EXISTS (SELECT 1 FROM agent_task_queue t JOIN task_token k ON k.task_id=t.id
 WHERE t.id=$5 AND t.chat_session_id=$1 AND t.runtime_id=$7 AND t.status='running'
 AND k.id=$8 AND k.user_id=$3 AND k.agent_id=$4 AND k.workspace_id=$2
 AND k.created_at>=t.dispatched_at AND k.expires_at>now())
 ON CONFLICT(chat_session_id,workspace_id,initiator_user_id,actor_type,actor_id,submission_id)
 DO UPDATE SET response=EXCLUDED.response
 WHERE chat_submission_receipt.response='"none"'::jsonb
 OR (chat_submission_receipt.response='"started"'::jsonb AND EXCLUDED.response='"returned"'::jsonb)
 OR EXCLUDED.response='"failed"'::jsonb`, b.Session(), b.Workspace, b.Owner, b.Agent, task.ID, req.Stage, rt.ID, parseUUID(req.Claim))
	if err != nil || tag.RowsAffected() == 0 || tx.Commit(ctx) != nil {
		privateDenied(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func repairClient(r *http.Request) bool {
	return r.Header.Get("X-Private-Review") == protocol.DaemonCapabilityPrivateRepairV2
}

func repairRuntime(rt db.AgentRuntime) bool {
	return runtimeHasCapability(rt.Metadata, protocol.DaemonCapabilityPrivateRepairV2)
}

// The caller holds the same session lock as regular sends. Silent completion
// deletes the hidden wake input in the completion transaction. Require both
// that absence and the durable result, never infer silence from missing text alone.
func acceptPrivateReview(ctx context.Context, tx pgx.Tx, q *db.Queries, b privatechat.Binding, id pgtype.UUID) error {
	return acceptSilentParent(ctx, tx, q, b, id, pgtype.UUID{})
}

func acceptPrivateRepair(ctx context.Context, tx pgx.Tx, q *db.Queries, b privatechat.Binding, original, legacy pgtype.UUID) error {
	return acceptSilentParent(ctx, tx, q, b, original, legacy)
}

func acceptSilentParent(ctx context.Context, tx pgx.Tx, q *db.Queries, b privatechat.Binding, id, legacy pgtype.UUID) error {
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
	if legacy.Valid && !repairRuntime(rt) {
		return pgx.ErrNoRows
	}
	var result []byte
	err = tx.QueryRow(ctx, `SELECT t.result FROM agent_task_queue t JOIN chat_session s ON s.id=t.chat_session_id
 WHERE s.id=$3 AND s.workspace_id=$1 AND `+privateTaskSQL+` AND t.id=$4 AND t.runtime_id=$5
 AND `+silentOriginalSQL+`
 AND t.context->'private_repair_of' IS NULL
 AND ($6::uuid IS NULL OR EXISTS(SELECT 1 FROM agent_task_queue v
 WHERE v.id=$6 AND v.chat_session_id=s.id AND v.agent_id=t.agent_id AND v.runtime_id=t.runtime_id
 AND v.created_at>=t.created_at AND v.id>t.id AND v.context->>'private_review_of'=t.id::text AND `+legacyReviewSQL+`))
 AND NOT EXISTS (SELECT 1 FROM agent_task_queue later WHERE later.chat_session_id=s.id
    AND later.id<>COALESCE($6,t.id) AND (later.created_at>=COALESCE(
 (SELECT created_at FROM agent_task_queue WHERE id=$6),t.created_at) OR later.id>COALESCE($6,t.id)))`,
		b.Workspace, b.Owner, b.Session(), id, rt.ID, legacy).Scan(&result)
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

// Only a pre-upgrade continuation can be repaired. Its result was
// redacted to an empty object in the completion transaction.
const legacyReviewSQL = `v.status='completed' AND v.completed_at IS NOT NULL AND v.result='{}'::jsonb
 AND v.initiator_user_id=$2 AND v.originator_user_id=$2 AND v.chat_input_task_id=v.id
 AND v.issue_id IS NULL AND v.autopilot_run_id IS NULL AND v.channel_context_revision IS NULL
 AND v.parent_task_id IS NULL AND v.context->>'private_wake'='true'
 AND v.context->'private_review_version' IS NULL
 AND v.context->'private_repair_of' IS NULL
 AND NOT EXISTS (SELECT 1 FROM chat_message WHERE task_id=v.id)
 AND NOT EXISTS (SELECT 1 FROM task_message WHERE task_id=v.id)
 AND NOT EXISTS (SELECT 1 FROM attachment WHERE task_id=v.id)`

// The grant and identity use the same input proof. A context field alone
// cannot vouch for a continuation. Both immutable receipts must agree.
const verifiedPrivateInputSQL = `(
 (t.context->'private_review_of' IS NULL AND t.context->'private_repair_of' IS NULL AND ` + trustedBatchSQL + `)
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
   AND c.response->>'review_of'=orig.id::text AND c.response->'repair_of' IS NULL
 AND r.response->'review_of' IS NULL AND r.response->'repair_of' IS NULL
 AND ((t.context->'private_repair_of' IS NULL AND c.response->>'task_id'=t.id::text)
 OR (t.context->>'private_review_version'='2' AND t.force_fresh_session
 AND EXISTS(SELECT 1 FROM chat_submission_receipt fix JOIN agent_task_queue v ON v.id::text=c.response->>'task_id'
 WHERE fix.actor_type='private_repair' AND fix.chat_session_id=c.chat_session_id AND fix.workspace_id=c.workspace_id
 AND fix.actor_id=c.actor_id AND fix.initiator_user_id=c.initiator_user_id
 AND fix.submission_id=c.submission_id AND fix.request_fingerprint=c.request_fingerprint
 AND fix.response->>'session_id'=s.id::text AND fix.response->>'task_id'=t.id::text
 AND fix.response->>'review_of'=orig.id::text AND fix.response->>'repair_of'=v.id::text
 AND t.context->>'private_repair_of'=v.id::text AND v.chat_session_id=s.id
 AND v.agent_id=t.agent_id AND v.runtime_id=t.runtime_id AND v.id<>t.id AND v.context->>'private_review_of'=orig.id::text
 AND ` + legacyReviewSQL + `)))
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
	if privatechat.IsRepair(task.Context) && (!repairRuntime(rt) || !requestHasClientCapability(r, protocol.DaemonCapabilityPrivateRepairV2)) {
		return false
	}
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
