package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/fieldlimit"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type chatQuestionCard struct {
	Question agentquestion.Payload `json:"question"`
	Status   string                `json:"status"`
}

// AskChatQuestion never accepts a destination from the agent.
func (h *Handler) AskChatQuestion(w http.ResponseWriter, r *http.Request) {
	task, ok := h.chatTurnTask(w, r)
	if !ok {
		return
	}
	ws := ctxWorkspaceID(r.Context())
	if task.Status != "running" || uuidToString(task.AgentID) != r.Header.Get("X-Agent-ID") || ws == "" {
		writeError(w, 403, "requires a running direct chat turn")
		return
	}
	var input agentquestion.Payload
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		writeError(w, 400, "invalid question")
		return
	}
	q, _, valid := normalizeCommentQuestion(w, &input, input.Text)
	if !valid {
		return
	}
	session, err := h.Queries.GetChatSession(r.Context(), task.ChatSessionID)
	if err != nil || session.IsProjectMain || session.IsProjectChannel || session.AgentID != task.AgentID || session.Status != "active" {
		writeError(w, 403, "requires a direct chat")
		return
	}
	if !agentquestion.RedactChatQuestion(&q) {
		writeError(w, 400, "invalid question or option identifier")
		return
	}
	content := agentquestion.RenderQuestion(q)
	if err := fieldlimit.CheckCommentContent(content, ""); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	card, _ := json.Marshal(chatQuestionCard{Question: q, Status: "open"})
	id := service.ChatQuestionID(task.ID)
	msg, err := h.Queries.CreateChatQuestion(r.Context(), db.CreateChatQuestionParams{
		MessageID: id, Content: content, Card: card, SessionID: session.ID, WorkspaceID: session.WorkspaceID, TurnID: task.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		msg, err = h.Queries.GetChatQuestion(r.Context(), db.GetChatQuestionParams{MessageID: id, SessionID: session.ID})
		var saved chatQuestionCard
		if err != nil || json.Unmarshal(msg.QuestionCard, &saved) != nil || !reflect.DeepEqual(saved.Question, q) {
			writeError(w, 409, "this turn cannot post another question")
			return
		}
	} else if err != nil {
		writeError(w, 500, "failed to save question")
		return
	}
	h.publishChatQuestionChange(session, msg.ID)
	writeJSON(w, 201, map[string]string{"chat_session_id": uuidToString(session.ID), "message_id": uuidToString(msg.ID)})
}

// Only invalidate the owner's transcript. No private text travels on the bus.
func (h *Handler) publishChatQuestionChange(s db.ChatSession, id pgtype.UUID) {
	sid := uuidToString(s.ID)
	h.publishChat(protocol.EventChatMessage, uuidToString(s.WorkspaceID), "member", uuidToString(s.CreatorID), sid, protocol.ChatMessagePayload{
		ChatSessionID: sid, MessageID: uuidToString(id), Role: "assistant",
	})
}

func (h *Handler) ListChatQuestions(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserID(w, r)
	if !ok {
		return
	}
	ws := ctxWorkspaceID(r.Context())
	if !h.requireChatOwnerAccess(w, r, uid, ws) {
		return
	}
	actor, id := h.resolveActor(r, uid, ws)
	if actor != "member" {
		writeError(w, 403, "members only")
		return
	}
	member, ok := h.workspaceMember(w, r, ws)
	if !ok {
		return
	}
	allowed, ok := h.accessibleAgentIDs(r.Context(), ws, actor, id, member.Role)
	if !ok {
		writeError(w, 500, "failed to resolve agent access")
		return
	}
	rows, err := h.Queries.ListPendingChatQuestions(r.Context(), db.ListPendingChatQuestionsParams{WorkspaceID: parseUUID(ws), CreatorID: parseUUID(uid)})
	if err != nil {
		writeError(w, 500, "failed to list questions")
		return
	}
	visible := make([]db.ListPendingChatQuestionsRow, 0, len(rows))
	for _, row := range rows {
		if _, ok := allowed[uuidToString(row.AgentID)]; ok && !hiddenPrivateChat(r.Context(), row.ChatSessionID, row.AgentID) {
			visible = append(visible, row)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, 200, visible)
}

type chatDecision struct {
	Status string                       `json:"status"`
	Answer *agentquestion.AnswerPayload `json:"answer,omitempty"`
}

// Match the issue card's conflict shape so other devices can distinguish
// dismissal from a saved answer without treating either as an agent outage.
func writeClosedChatQuestion(w http.ResponseWriter, status string) {
	writeJSON(w, http.StatusConflict, map[string]any{"error": "question already closed", "question": map[string]bool{"question_dismissed": status == "dismissed"}})
}

func (h *Handler) RespondChatQuestion(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserID(w, r)
	if !ok {
		return
	}
	ws := ctxWorkspaceID(r.Context())
	actor, actorID := h.resolveActor(r, uid, ws)
	if actor != "member" {
		writeError(w, 403, "only the chat owner can respond")
		return
	}
	s, ok := h.gatePublicChatSessionForUser(w, r, uid, ws, chi.URLParam(r, "sessionId"))
	if !ok {
		return
	}
	if s.IsProjectMain || s.Status != "active" {
		writeError(w, 409, "requires an active direct chat")
		return
	}
	mid, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "messageId"), "message id")
	if !ok {
		return
	}
	msg, err := h.Queries.GetChatQuestion(r.Context(), db.GetChatQuestionParams{SessionID: s.ID, MessageID: mid})
	var card chatQuestionCard
	if err != nil || json.Unmarshal(msg.QuestionCard, &card) != nil {
		writeError(w, 404, "question not found")
		return
	}
	if card.Status != "open" {
		writeClosedChatQuestion(w, card.Status)
		return
	}
	var req struct {
		Action  string                 `json:"action"`
		Answers []agentquestion.Answer `json:"answers"`
		Note    string                 `json:"note"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		writeError(w, 400, "invalid response")
		return
	}
	params := db.CloseChatQuestionParams{SessionID: s.ID, MessageID: mid}
	switch req.Action {
	case "dismiss":
		params.Decision = []byte(`{"status":"dismissed"}`)
		_, err = h.Queries.CloseChatQuestion(r.Context(), params)
	case "answer":
		answers, e := agentquestion.NormalizeAnswers(card.Question, req.Answers)
		note, nerr := agentquestion.NormalizeNote(req.Note)
		if e != nil || nerr != nil || len(answers) == 0 && note == "" {
			writeError(w, 400, "invalid answer")
			return
		}
		agent, e := h.Queries.GetAgent(r.Context(), s.AgentID)
		if e != nil || !h.canInvokeAgent(r.Context(), agent, actor, actorID, h.invokeOriginatorFromRequest(r, actor, actorID), ws) {
			h.writeDispatchBlocked(w, 403, ReasonInvocationNotAllowed)
			return
		}
		if verdict, e := service.AgentReadiness(r.Context(), h.runtimeLookup(obsmetrics.RuntimeLookupSourceChat), agent); e != nil || verdict.Blocked() {
			writeError(w, 409, "chat agent unavailable")
			return
		}
		answer := agentquestion.AnswerPayload{QuestionCommentID: uuidToString(mid), Answers: answers, Note: note}
		params.Decision, _ = json.Marshal(chatDecision{Status: "answered", Answer: &answer})
		_, err = h.TaskService.AnswerChatQuestion(r.Context(), s, agent, params, agentquestion.RenderAnswer(card.Question, answer))
	default:
		writeError(w, 400, "expected answer or dismiss")
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		latest, e := h.Queries.GetChatQuestion(r.Context(), db.GetChatQuestionParams{SessionID: s.ID, MessageID: mid})
		if e != nil || json.Unmarshal(latest.QuestionCard, &card) != nil || card.Status == "open" {
			writeError(w, 409, "question unavailable")
			return
		}
		writeClosedChatQuestion(w, card.Status)
		return
	}
	if err != nil {
		writeError(w, 500, "could not save response")
		return
	}
	h.publishChatQuestionChange(s, mid)
	writeJSON(w, 200, map[string]string{"message_id": uuidToString(mid)})
}
