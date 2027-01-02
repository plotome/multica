package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/privatechat"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// The selector routes a verified login. It never authenticates a request.
func privateDesktopRequested(r *http.Request, user pgtype.UUID) bool {
	if r.URL.Query().Get("desktop") != "1" {
		return false
	}
	b, enabled := privatechat.Load()
	return enabled && b.Owner == user
}

func privateLogin(ctx context.Context, user string) bool {
	p, ok := middleware.PrincipalFromContext(ctx)
	return privateBrowserLogin(ctx, user) || (ok && p.UserID == user &&
		p.CredentialType == middleware.CredentialSessionBearer &&
		p.Client == auth.SessionClientDesktop && !middleware.IsPersonalAccessToken(ctx))
}

func privateBrowserLogin(ctx context.Context, user string) bool {
	p, ok := middleware.PrincipalFromContext(ctx)
	return ok && p.UserID == user && p.CredentialType == middleware.CredentialSessionCookie &&
		p.Client == auth.SessionClientLogin && !middleware.IsPersonalAccessToken(ctx)
}

func hiddenPrivateChat(ctx context.Context, session, agent pgtype.UUID) bool {
	if !session.Valid || session.Bytes[6]>>4 != 8 {
		return false
	}
	p, _ := middleware.PrincipalFromContext(ctx)
	if b, ok := privatechat.Load(); ok && b.Session() == session {
		return !privateLogin(ctx, b.Owner.String())
	}
	return privatechat.Dedicated(session, parseUUIDOrInvalid(ctxWorkspaceID(ctx)), parseUUIDOrInvalid(p.UserID), agent) && !privateLogin(ctx, p.UserID)
}

func nativeChatSender(r *http.Request, user, kind, id string) bool {
	return privateLogin(r.Context(), user) && kind == "member" && id == user && r.Header.Get("X-Actor-Source") == ""
}

// Older shared login/handoff grants are ambiguous and remain observable
// as coverage gaps. Exclude only credentials we know came from automation.
func machineChatSender(r *http.Request, kind string) bool {
	p, _ := middleware.PrincipalFromContext(r.Context())
	return actsAsAgent(r, kind) || middleware.IsPersonalAccessToken(r.Context()) ||
		p.CredentialType == middleware.CredentialPAT || p.CredentialType == middleware.CredentialMCPOAuth ||
		p.CredentialType == middleware.CredentialTaskToken || p.CredentialType == middleware.CredentialDaemonToken ||
		p.Client == auth.SessionClientCLICode
}

func privateService(r *http.Request, b privatechat.Binding) bool {
	p, ok := middleware.PersonalAccessTokenFromContext(r.Context())
	return ok && (p.AuthType == "" || p.AuthType == "pat") && p.UserID == b.Service.String() && p.TokenID == b.Token.String() &&
		(p.WorkspaceID == "" || p.WorkspaceID == b.Workspace.String())
}

func privateDenied(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, "private chat unavailable")
}

// Scope comes exclusively from the server binding and verified credentials.
// Check both ends of the runtime binding to avoid dispatch after a transfer.
func (h *Handler) privateBinding(w http.ResponseWriter, r *http.Request, allowService, allowTask bool) (privatechat.Binding, string, privateParents, bool) {
	w.Header().Set("Cache-Control", "no-store")
	b, enabled := privatechat.Load()
	ctx := r.Context()
	p, verified := middleware.PrincipalFromContext(ctx)
	serviceOK := allowService && p.CredentialType == middleware.CredentialPAT && p.UserID == b.Service.String() && privateService(r, b)
	taskOK := allowTask && p.CredentialType == middleware.CredentialTaskToken && p.AgentID == b.Agent.String() && p.TaskID != "" && p.UserID == b.Owner.String()
	deny := func() (privatechat.Binding, string, privateParents, bool) {
		privateDenied(w)
		return privatechat.Binding{}, "", privateParents{}, false
	}
	if !enabled || !verified || ctxWorkspaceID(ctx) != b.Workspace.String() || (!serviceOK && !taskOK) {
		return deny()
	}
	if _, err := h.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: b.Owner, WorkspaceID: b.Workspace}); err != nil {
		return deny()
	}
	a, err := h.Queries.GetAgent(ctx, b.Agent)
	if err != nil || a.WorkspaceID != b.Workspace || a.OwnerID != b.Owner || a.ArchivedAt.Valid || !a.RuntimeID.Valid {
		return deny()
	}
	rt, err := h.Queries.GetAgentRuntime(ctx, a.RuntimeID)
	if err != nil || rt.OwnerID != b.Owner || rt.WorkspaceID != b.Workspace {
		return deny()
	}
	if allowed, err := h.TaskService.MemberMayInvokeAgent(ctx, b.Agent, b.Owner); err != nil || !allowed {
		return deny()
	}
	if serviceOK {
		return b, "", privateParents{}, true
	}
	var allowed bool
	var review, repair string
	err = h.DB.QueryRow(ctx, `SELECT true, COALESCE(t.context->>'private_review_of',''),COALESCE(t.context->>'private_repair_of','') FROM chat_session s JOIN agent_task_queue t ON t.chat_session_id=s.id
 WHERE `+privateSessionSQL+` AND s.id=$3 AND s.agent_id=$4 AND s.status='active' AND s.project_id IS NULL
 AND t.id=$5::uuid AND t.status='running' AND t.runtime_id=$6 AND `+privateTaskSQL+`
 AND `+verifiedPrivateInputSQL,
		b.Workspace, b.Owner, b.Session(), b.Agent, p.TaskID, a.RuntimeID, b.Instruction).Scan(&allowed, &review, &repair)
	if err != nil || !allowed {
		return deny()
	}
	return b, p.TaskID, privateParents{review, repair}, true
}

type privateParents struct{ review, repair string }

func (h *Handler) PrivateChatIdentity(w http.ResponseWriter, r *http.Request) {
	b, task, review, ok := h.privateBinding(w, r, false, true)
	if !ok {
		return
	}
	out := map[string]string{"owner_id": b.Owner.String(), "agent_id": b.Agent.String(), "workspace_id": b.Workspace.String(), "session_id": b.Session().String(), "task_id": task}
	if review.review != "" {
		out["review_of"] = review.review
	}
	if review.repair != "" {
		out["repair_of"] = review.repair
	}
	writeJSON(w, http.StatusOK, out)
}

type privateWakeResult struct {
	RepairOf    string `json:"repair_of,omitempty"`
	RepairReady bool   `json:"repair_ready,omitempty"`
	Trace       string `json:"review_trace,omitempty"`

	Session  string `json:"session_id"`
	Task     string `json:"task_id"`
	Replay   bool   `json:"replayed"`
	Ready    bool   `json:"review_ready,omitempty"`
	ReviewOf string `json:"review_of,omitempty"`
}

func (h *Handler) PrivateChatWake(w http.ResponseWriter, r *http.Request) {
	b, _, _, ok := h.privateBinding(w, r, true, false)
	if !ok {
		return
	}
	var input struct {
		Key    string          `json:"key"`
		Repair json.RawMessage `json:"repair_after,omitempty"`
		Resume json.RawMessage `json:"resume_after,omitempty"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if r.URL.RawQuery != "" || d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
		writeError(w, 400, "expected key and optional resume_after")
		return
	}
	key, sum := privatechat.WakeKey(input.Key)
	if !key.Valid {
		writeError(w, 400, "invalid key")
		return
	}
	var original string
	if input.Resume != nil {
		if json.Unmarshal(input.Resume, &original) != nil || !validPrivateTaskID(original) {
			writeError(w, 400, "invalid resume_after")
			return
		}
	}
	var repair string
	if input.Repair != nil && (original == "" || json.Unmarshal(input.Repair, &repair) != nil || !validPrivateTaskID(repair) || repair == original || !repairClient(r)) {
		writeError(w, 400, "invalid repair_after")
		return
	}
	out, err := h.enqueuePrivate(r, b, key, sum, original, repair)
	if err != nil {
		writeError(w, 409, "private turn unavailable")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) enqueuePrivate(r *http.Request, b privatechat.Binding, key pgtype.UUID, sum []byte, original, repair string) (privateWakeResult, error) {
	var out privateWakeResult
	ctx := r.Context()
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	sid := b.Session()
	// Serialize even the first send, before there is a session row to lock.
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", sid.String()); err != nil {
		return out, err
	}
	if _, err = q.LockWorkspaceForChatSessionCreate(ctx, b.Workspace); err != nil {
		return out, err
	}
	session, err := q.LockChatSessionForEnqueue(ctx, sid)
	if errors.Is(err, pgx.ErrNoRows) && original == "" {
		session, err = q.CreateChatSession(ctx, db.CreateChatSessionParams{ID: sid, WorkspaceID: b.Workspace, AgentID: b.Agent, CreatorID: b.Owner, Title: "Private chat"})
	}
	if err != nil {
		return out, err
	}
	if session.AgentID != b.Agent || session.CreatorID != b.Owner || session.WorkspaceID != b.Workspace || session.Status != "active" || session.ProjectID.Valid || session.IsProjectMain || session.IsProjectChannel || session.IsAgentIntro {
		return out, pgx.ErrNoRows
	}
	var clean bool
	err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM chat_session s WHERE "+privateSessionSQL+" AND s.id=$3)", b.Workspace, b.Owner, sid).Scan(&clean)
	if err != nil {
		return out, err
	}
	if !clean {
		return out, pgx.ErrNoRows
	}
	receipt := db.GetChatSubmissionReceiptParams{ChatSessionID: sid, WorkspaceID: b.Workspace, InitiatorUserID: b.Owner, ActorType: "private_wake", ActorID: b.Agent, SubmissionID: key}
	prev, err := q.GetChatSubmissionReceipt(ctx, receipt)
	if original != "" {
		var root privateWakeResult
		if err != nil || !bytes.Equal(sum, prev.RequestFingerprint) || json.Unmarshal(prev.Response, &root) != nil ||
			root.Session != sid.String() || root.Task != original || root.ReviewOf != "" || root.RepairOf != "" || root.Replay {
			return out, pgx.ErrNoRows
		}
		// A second namespace preserves the original response, including after
		// cancellation, runtime changes or another turn in the same session.
		receipt.ActorType = "private_review"
		prev, err = q.GetChatSubmissionReceipt(ctx, receipt)
		if repair != "" {
			var legacy privateWakeResult
			if err != nil || !bytes.Equal(sum, prev.RequestFingerprint) || json.Unmarshal(prev.Response, &legacy) != nil || legacy.Session != sid.String() || legacy.Task != repair || legacy.ReviewOf != original || legacy.RepairOf != "" || legacy.Replay {
				return out, pgx.ErrNoRows
			}
			receipt.ActorType = "private_repair"
			prev, err = q.GetChatSubmissionReceipt(ctx, receipt)
		}
	}
	if err == nil {
		if !bytes.Equal(sum, prev.RequestFingerprint) || json.Unmarshal(prev.Response, &out) != nil || out.Session != sid.String() || !validPrivateTaskID(out.Task) || out.Task == original || out.ReviewOf != original || out.RepairOf != repair || out.Task == repair || out.Replay {
			return out, pgx.ErrNoRows
		}
		out.Replay = true
		out.Trace = ""
		out.RepairReady = false
		if repairClient(r) {
			out.Trace = readReviewTrace(ctx, q, b, parseUUID(out.Task))
			if original != "" && repair == "" {
				out.RepairReady = acceptPrivateRepair(ctx, tx, q, b, parseUUID(original), parseUUID(out.Task)) == nil
			}
		}
		out.Ready = original == "" && privateReviewReady(ctx, q, b)
		return out, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	meta := map[string]any{"private_wake": true}
	if original != "" {
		if repair != "" {
			err = acceptPrivateRepair(ctx, tx, q, b, parseUUID(original), parseUUID(repair))
			meta["private_repair_of"] = repair
		} else {
			err = acceptPrivateReview(ctx, tx, q, b, parseUUID(original))
		}
		if err != nil {
			return out, err
		}
		meta["private_review_of"] = original
		meta["private_review_version"] = 2
	}
	taskContext, _ := json.Marshal(meta)
	task, err := h.TaskService.EnqueueAutomatedChatTurnTx(ctx, q, service.AutomatedChatTurnParams{
		ChatSessionID: sid, RequesterID: b.Owner, Content: b.Instruction, TaskContext: taskContext, ForceFreshSession: original != "",
	})
	if err != nil {
		return out, err
	}
	var valid bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN agent_runtime rt ON rt.id=a.runtime_id WHERE a.id=$1 AND a.workspace_id=$2 AND a.owner_id=$3 AND rt.owner_id=$3 AND rt.workspace_id=$2 AND rt.id=$4)`, b.Agent, b.Workspace, b.Owner, task.RuntimeID).Scan(&valid)
	if err != nil {
		return out, err
	}
	if !valid {
		return out, pgx.ErrNoRows
	}
	out = privateWakeResult{Session: sid.String(), Task: task.ID.String(), ReviewOf: original, RepairOf: repair}
	raw, _ := json.Marshal(out)
	err = q.CreateChatSubmissionReceipt(ctx, db.CreateChatSubmissionReceiptParams{ChatSessionID: sid, WorkspaceID: b.Workspace, InitiatorUserID: b.Owner, ActorType: receipt.ActorType, ActorID: b.Agent, SubmissionID: key, Response: raw, RequestFingerprint: sum})
	if err != nil {
		return out, err
	}
	out.Ready = original == "" && privateReviewReady(ctx, q, b)
	if err = tx.Commit(ctx); err != nil {
		return out, err
	}
	h.TaskService.FinalizeAutomatedChatTurnEnqueue(ctx, task)
	return out, nil
}

const privateSessionSQL = `s.workspace_id=$1 AND s.creator_id=$2 AND NOT s.is_project_main
 AND NOT s.is_project_channel AND NOT s.is_agent_intro
 AND NOT EXISTS(SELECT 1 FROM channel_chat_session_binding c WHERE c.chat_session_id=s.id)
 AND NOT EXISTS(SELECT 1 FROM lark_chat_session_binding c WHERE c.chat_session_id=s.id)`

const privateTaskSQL = `t.agent_id=s.agent_id AND t.initiator_user_id=$2 AND t.originator_user_id=$2
 AND t.issue_id IS NULL AND t.autopilot_run_id IS NULL AND t.channel_context_revision IS NULL`

const nativeInputSQL = `(i.message_kind='message' AND NOT i.channel_ingested AND i.quoted_message_id IS NULL AND i.wakeup_id IS NULL
 AND EXISTS(SELECT 1 FROM chat_submission_receipt r WHERE r.chat_session_id=s.id AND r.workspace_id=$1 AND r.initiator_user_id=$2
 AND r.actor_type='native_login' AND r.actor_id=$2 AND r.submission_id=i.id
 AND r.response->>'agent_id'=s.agent_id::text AND r.request_fingerprint=sha256(convert_to(i.content,'UTF8'))))`

const privateWakeSQL = `(i.message_kind='wakeup' AND NOT i.channel_ingested AND s.id=$3 AND EXISTS(
 SELECT 1 FROM chat_submission_receipt r WHERE r.chat_session_id=s.id AND r.workspace_id=$1 AND r.initiator_user_id=$2
 AND r.actor_type='private_wake' AND r.actor_id=s.agent_id AND r.response->>'task_id'=i.task_id::text))`

// A human steer cannot vouch for the original task or a machine sibling.
// A requeued steer becomes a root and retains its immutable message ID.
const trustedBatchSQL = `(SELECT bool_and(` + nativeInputSQL + ` OR ` + privateWakeSQL + `)
 AND bool_or(NOT EXISTS(SELECT 1 FROM chat_task_supplement x
 WHERE x.message_id=i.id AND x.status<>'requeued'))
 FROM chat_message i WHERE i.chat_session_id=s.id AND i.role='user'
 AND i.task_id=t.chat_input_task_id)`

// Count raw direct inputs independently of task and proof availability.
// Only trusted rows carry content out of SQL. Read both in one snapshot,
// looking outside the window for the original input batch of later replies.
const privateSourceSQL = `SELECT m.id,s.id,s.agent_id,m.role,
 CASE WHEN ` + privateTaskSQL + ` AND
 ((m.role='user' AND EXISTS(SELECT 1 FROM chat_message i WHERE i.id=m.id AND ` + nativeInputSQL + `))
 OR (m.role='assistant' AND t.status='completed' AND ` + trustedBatchSQL + `))
 THEN m.content END,m.created_at
 FROM chat_session s JOIN chat_message m ON m.chat_session_id=s.id
 LEFT JOIN agent_task_queue t ON t.id=m.task_id AND t.chat_session_id=s.id
 WHERE ` + privateSessionSQL + `
 AND m.created_at >= $4 AND m.created_at < $5 AND m.message_kind='message'
 AND m.role IN ('user','assistant')
 AND NOT m.channel_ingested AND m.quoted_message_id IS NULL AND m.wakeup_id IS NULL
 AND m.failure_reason IS NULL AND m.question_card IS NULL AND m.channel_outbound_type IS NULL
 AND m.channel_context_revision IS NULL AND t.channel_context_revision IS NULL
 AND t.autopilot_run_id IS NULL AND t.issue_id IS NULL
 AND (t.context->>'chat_input_actor_type' IS DISTINCT FROM 'agent'
      OR EXISTS (SELECT 1 FROM chat_task_supplement x WHERE x.message_id=m.id))
 AND NOT EXISTS (SELECT 1 FROM chat_submission_receipt r
 WHERE r.chat_session_id=s.id AND r.workspace_id=$1
 AND ((r.actor_type='machine_input' AND r.submission_id=m.id)
 OR (r.actor_type='agent' AND r.response->>'message_id'=m.id::text)))
 ORDER BY m.created_at,m.id`

type privateCoverage struct {
	Agent    pgtype.UUID `json:"agent_id"`
	Observed int         `json:"observed"`
	Eligible int         `json:"eligible"`
}

type privateMessage struct {
	ID      pgtype.UUID `json:"id"`
	Session pgtype.UUID `json:"session_id"`
	Agent   pgtype.UUID `json:"agent_id"`
	Role    string      `json:"role"`
	Text    string      `json:"text"`
	TS      time.Time   `json:"ts"`
}

func (h *Handler) PrivateChatSource(w http.ResponseWriter, r *http.Request) {
	b, _, _, ok := h.privateBinding(w, r, true, true)
	if !ok {
		return
	}
	since, e1 := privatechat.Boundary(r.URL.Query().Get("since"))
	until, e2 := privatechat.Boundary(r.URL.Query().Get("until"))
	if e1 != nil || e2 != nil || until.Before(since) {
		writeError(w, 400, "invalid source interval")
		return
	}
	rows, err := h.DB.Query(r.Context(), privateSourceSQL, b.Workspace, b.Owner, b.Session(), since, until)
	if err != nil {
		writeError(w, 500, "private source unavailable")
		return
	}
	defer rows.Close()
	messages := []privateMessage{}
	coverage := []privateCoverage{}
	byAgent := make(map[pgtype.UUID]int)
	for rows.Next() {
		var m privateMessage
		var content pgtype.Text
		if err := rows.Scan(&m.ID, &m.Session, &m.Agent, &m.Role, &content, &m.TS); err != nil {
			writeError(w, 500, "private source unavailable")
			return
		}
		if m.Role == "user" {
			idx, exists := byAgent[m.Agent]
			if !exists {
				idx = len(coverage)
				byAgent[m.Agent] = idx
				coverage = append(coverage, privateCoverage{Agent: m.Agent})
			}
			coverage[idx].Observed++
			if content.Valid {
				coverage[idx].Eligible++
			}
		}
		if content.Valid {
			m.Text = content.String
			messages = append(messages, m)
		}
	}
	if rows.Err() != nil {
		writeError(w, 500, "private source unavailable")
		return
	}
	writeJSON(w, 200, map[string]any{"messages": messages, "coverage": coverage})
}
