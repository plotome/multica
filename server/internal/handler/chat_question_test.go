package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestDirectChatQuestionLifecycle(t *testing.T) {
	agent := createHandlerTestAgent(t, "Decision", []byte("[]"))
	sid := createHandlerTestChatSession(t, agent)
	send := func(content string) {
		w := httptest.NewRecorder()
		testHandler.SendChatMessage(w, withChatTestWorkspaceCtx(t, withURLParam(newRequest("POST", "/", map[string]string{"content": content}), "sessionId", sid)))
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body)
		}
	}
	send("Plan")
	var task string
	if err := testPool.QueryRow(t.Context(), "SELECT id FROM agent_task_queue WHERE chat_session_id=$1", sid).Scan(&task); err != nil {
		t.Fatal(err)
	}
	markTaskRunning(t, t.Context(), task)
	secret := strings.Repeat("abcdef0123", 4)
	ask := func() string {
		r := withChatTestWorkspaceCtx(t, newRequest("POST", "/", map[string]any{"questions": []any{map[string]any{"id": "format", "title": "Export format? mat_" + secret, "options": []any{map[string]string{"id": "a", "label": "PDF"}, map[string]string{"id": "b", "label": "CSV"}}}}}))
		r.Header.Set("X-Actor-Source", "task_token")
		r.Header.Set("X-Task-ID", task)
		r.Header.Set("X-Agent-ID", agent)
		w := httptest.NewRecorder()
		testHandler.AskChatQuestion(w, r)
		var receipt map[string]string
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt["chat_session_id"] != sid || receipt["message_id"] == "" {
			t.Fatal(w.Code, w.Body)
		}
		return receipt["message_id"]
	}
	mid := ask()
	if ask() != mid {
		t.Fatal("retry created another message")
	}
	if _, err := testHandler.TaskService.CompleteTask(t.Context(), parseUUID(task), completeResult(t, ""), "", "", "", false, "", ""); err != nil {
		t.Fatal(err)
	}
	if rows := assistantRows(t, t.Context(), sid); len(rows) != 1 {
		t.Fatalf("want only the question after empty completion, got %d messages", len(rows))
	}
	send("What do you recommend?")
	read := func(handler http.HandlerFunc, user string) *httptest.ResponseRecorder {
		r := withChatTestWorkspaceCtx(t, withURLParam(newRequest("GET", "/", nil), "sessionId", sid))
		r.Header.Set("X-User-ID", user)
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	if w := read(testHandler.ListChatMessages, testUserID); w.Code != 200 || !strings.Contains(w.Body.String(), "question_card") || !strings.Contains(w.Body.String(), "- PDF") || strings.Contains(w.Body.String(), secret) {
		t.Fatal(w.Code, w.Body)
	}
	if w := read(testHandler.ListChatQuestions, testUserID); w.Code != 200 || !strings.Contains(w.Body.String(), mid) || strings.Contains(w.Body.String(), secret) {
		t.Fatal(w.Code, w.Body)
	}
	respond := func() *http.Request {
		r := newRequest("POST", "/", map[string]any{"action": "answer", "answers": []any{map[string]any{"question_id": "format", "option_ids": []string{"a"}}}})
		return withChatTestWorkspaceCtx(t, testutil.WithURLParams(r, "sessionId", sid, "messageId", mid))
	}
	other := createWorkspaceMemberUser(t, "Viewer", fmt.Sprintf("viewer-%d@multica.test", time.Now().UnixNano()))
	if w := read(testHandler.ListChatMessages, other); w.Code != 403 || strings.Contains(w.Body.String(), "PDF") {
		t.Fatal("private message leaked", w.Code)
	}
	if w := read(testHandler.ListChatQuestions, other); strings.Contains(w.Body.String(), mid) {
		t.Fatal("private question leaked")
	}
	bad := respond()
	bad.Header.Set("X-User-ID", other)
	w := httptest.NewRecorder()
	testHandler.RespondChatQuestion(w, bad)
	if w.Code != 403 {
		t.Fatal(w.Code, w.Body)
	}
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		r := respond()
		go func() { w := httptest.NewRecorder(); testHandler.RespondChatQuestion(w, r); results <- w }()
	}
	codes := map[int]int{}
	for range 2 {
		w := <-results
		codes[w.Code]++
		if w.Code == 409 && !strings.Contains(w.Body.String(), `"question_dismissed":false`) {
			t.Fatal(w.Body)
		}
	}
	if codes[200] != 1 || codes[409] != 1 {
		t.Fatal(codes)
	}
	if w := read(testHandler.ListChatQuestions, testUserID); w.Code != 200 || strings.Contains(w.Body.String(), mid) {
		t.Fatal(w.Code, w.Body)
	}
	if w := read(testHandler.ListChatMessages, testUserID); w.Code != 200 || !strings.Contains(w.Body.String(), `"answered"`) {
		t.Fatal(w.Code, w.Body)
	}
	var ids []string
	if err := testPool.QueryRow(t.Context(), `SELECT array_agg(a.id::text) FROM chat_message m JOIN agent_task_queue a ON m.task_id=a.id WHERE m.chat_session_id=$1 AND m.role='user' AND m.content LIKE 'Answered the question:%'`, sid).Scan(&ids); err != nil || len(ids) != 1 {
		t.Fatal(ids, err)
	}
	wantInOrder(t, claimChatTask(t, ids[0]).ChatMessage, "Answered the question:", "Export format", "PDF")
}
