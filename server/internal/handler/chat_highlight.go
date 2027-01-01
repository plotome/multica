package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/privatechat"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) ListChatHighlights(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserID(w, r)
	if !ok {
		return
	}
	ws := ctxWorkspaceID(r.Context())
	if !h.requireChatOwnerAccess(w, r, uid, ws) {
		return
	}
	h.listHighlightsForMember(w, r, uid, ws, false)
}

// ExportBoundChatHighlights uses only the fixed service binding. No request
// parameter chooses an owner. Never send surrounding unselected text.
func (h *Handler) ExportBoundChatHighlights(w http.ResponseWriter, r *http.Request) {
	b, _, _, ok := h.privateBinding(w, r, true, false)
	if !ok {
		return
	}
	h.listHighlightsForMember(w, r, b.Owner.String(), b.Workspace.String(), true)
}

func (h *Handler) listHighlightsForMember(w http.ResponseWriter, r *http.Request, uid, ws string, bound bool) {
	member, err := h.Queries.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{UserID: parseUUID(uid), WorkspaceID: parseUUID(ws)})
	if err != nil {
		writeError(w, 403, "workspace unavailable")
		return
	}
	allowed, ok := h.accessibleAgentIDs(r.Context(), ws, "member", uid, member.Role)
	if !ok {
		writeError(w, 500, "failed to resolve agent access")
		return
	}
	params := db.ListChatHighlightsParams{WorkspaceID: parseUUID(ws), UserID: parseUUID(uid)}
	if sid := r.URL.Query().Get("session_id"); sid != "" && !bound {
		params.SessionID, ok = parseUUIDOrBadRequest(w, sid, "session id")
		if !ok {
			return
		}
	}
	rows, err := h.Queries.ListChatHighlights(r.Context(), params)
	if err != nil {
		writeError(w, 500, "failed to load highlights")
		return
	}
	visible := rows[:0]
	for _, row := range rows {
		// The scheduler principal differs from the source owner. Check the
		// latter even if its former dedicated agent has been replaced.
		if bound && privatechat.Dedicated(row.SessionID, params.WorkspaceID, params.UserID, row.AgentID) {
			continue
		}
		if _, ok := allowed[uuidToString(row.AgentID)]; ok && !hiddenPrivateChat(r.Context(), row.SessionID, row.AgentID) {
			if bound || r.URL.Query().Get("export") == "1" {
				row.Prefix = ""
				row.Suffix = ""
			}
			visible = append(visible, row)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if bound || r.URL.Query().Get("export") == "1" && !params.SessionID.Valid {
		writeJSON(w, 200, map[string]any{"user_id": uid, "workspace_id": ws, "highlights": visible, "count": len(visible)})
		return
	}
	writeJSON(w, 200, visible)
}

// Anchors index rendered text, not Markdown. A personal excerpt is never
// substituted for the original message in chat history or agent context.
type highlightInput struct {
	MessageID string `json:"message_id"`
	Quote     string `json:"quote"`
	Prefix    string `json:"prefix"`
	Suffix    string `json:"suffix"`
	Start     int32  `json:"start_offset"`
	Note      string `json:"note"`
}

func (in highlightInput) validAnchor() bool {
	return in.Start >= 0 && strings.TrimSpace(in.Quote) != "" && utf8.RuneCountInString(in.Quote) <= 4000 && len(in.Prefix) <= 128 && len(in.Suffix) <= 128
}

func (h *Handler) WriteChatHighlight(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserID(w, r)
	if !ok {
		return
	}
	s, ok := h.gatePublicChatSessionForUser(w, r, uid, ctxWorkspaceID(r.Context()), chi.URLParam(r, "sessionId"))
	if !ok {
		return
	}
	var in highlightInput
	if r.Method != http.MethodDelete && (json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&in) != nil || utf8.RuneCountInString(in.Note) > 4000) {
		writeError(w, 400, "invalid highlight")
		return
	}
	var n int64
	var err error
	if r.Method == http.MethodPost {
		mid, ok := parseUUIDOrBadRequest(w, in.MessageID, "message id")
		if !ok {
			return
		}
		if !in.validAnchor() {
			writeError(w, 400, "invalid selection")
			return
		}
		n, err = h.Queries.CreateChatHighlight(r.Context(), db.CreateChatHighlightParams{MessageID: mid, SessionID: s.ID, WorkspaceID: s.WorkspaceID, UserID: s.CreatorID, StartOffset: in.Start, Quote: in.Quote, Prefix: in.Prefix, Suffix: in.Suffix, Note: in.Note})
	} else {
		id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "highlightId"), "highlight id")
		if !ok {
			return
		}
		if r.Method == http.MethodDelete {
			n, err = h.Queries.DeleteChatHighlight(r.Context(), db.DeleteChatHighlightParams{ID: id, UserID: s.CreatorID, SessionID: s.ID, WorkspaceID: s.WorkspaceID})
		} else {
			n, err = h.Queries.EditChatHighlight(r.Context(), db.EditChatHighlightParams{ID: id, UserID: s.CreatorID, SessionID: s.ID, WorkspaceID: s.WorkspaceID, Note: in.Note})
		}
	}
	if err != nil {
		writeError(w, 500, "could not save highlight")
		return
	}
	if n == 0 {
		writeError(w, 409, "source unavailable or selection already saved")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
