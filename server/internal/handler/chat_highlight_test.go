package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatHighlightAnchor(t *testing.T) {
	for _, input := range []highlightInput{{Quote: " "}, {Quote: "a", Start: -1}, {Quote: strings.Repeat("中", 4001)}} {
		if input.validAnchor() {
			t.Fatal("invalid anchor accepted")
		}
	}
	if !(highlightInput{Quote: "选中一段🌿", Start: 2}).validAnchor() {
		t.Fatal("valid anchor rejected")
	}
}
func TestChatHighlightLifecycle(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	agent := createHandlerTestAgent(t, "HighlightAgent", []byte("[]"))
	sid := createHandlerTestChatSession(t, agent)
	history := seedQuoteHistory(t, sid)
	request := func(method, session, id string, body any, status int) []byte {
		t.Helper()
		req := withChatTestWorkspaceCtx(t, newRequest(method, "/api/chat/highlights?session_id="+session, body))
		req = withURLParams(req, "sessionId", session, "highlightId", id)
		w := httptest.NewRecorder()
		if method == http.MethodGet {
			testHandler.ListChatHighlights(w, req)
		} else {
			testHandler.WriteChatHighlight(w, req)
		}
		if w.Code != status {
			t.Fatalf("%s expected %d got %d: %s", method, status, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	other := createHandlerTestChatSession(t, agent)
	seedQuoteHistory(t, other)
	selection := highlightInput{MessageID: history.planA, Quote: "Plan A"}
	request("POST", other, "", selection, 409)
	request("POST", sid, "", selection, 204)
	request("POST", sid, "", selection, 409)
	list := func() []map[string]any {
		var rows []map[string]any
		if err := json.Unmarshal(request("GET", sid, "", nil, 200), &rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := list()
	if len(rows) != 1 || rows[0]["quote"] != "Plan A" {
		t.Fatal(rows)
	}
	id := rows[0]["id"].(string)
	request("PATCH", other, id, highlightInput{Note: "wrong"}, 409)
	request("PATCH", sid, id, highlightInput{Note: "keep"}, 204)
	if list()[0]["note"] != "keep" {
		t.Fatal("note missing")
	}
	request("DELETE", sid, id, nil, 204)
	if len(list()) != 0 {
		t.Fatal("delete failed")
	}
	request("POST", sid, "", highlightInput{MessageID: history.askA, Quote: "Draft"}, 204)
	dbfx.Exec(t, "DELETE FROM chat_message WHERE id=$1", history.askA)
	if dbfx.Count(t, "SELECT count(*) FROM chat_highlight WHERE message_id=$1", history.askA) != 0 {
		t.Fatal("orphaned highlight")
	}
}
