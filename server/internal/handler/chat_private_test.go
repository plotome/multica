package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/privatechat"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestPrivateChatLifecycle(t *testing.T) {
	ctx := context.Background()
	agent := createHandlerTestAgent(t, "Private chat fixture", []byte("[]"))
	b := privatechat.Binding{Owner: parseUUID(testUserID), Workspace: parseUUID(testWorkspaceID), Agent: parseUUID(agent),
		Service: parseUUID(uuid.NewString()), Token: parseUUID(uuid.NewString()), Instruction: "Review the pending items"}
	config, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, testutil.DeleteChatSessionByID, b.Session().String()) })
	pat := middleware.PATAuth{TokenID: b.Token.String(), UserID: b.Service.String()}
	serviceReq := func(key string) *http.Request {
		req := withChatTestWorkspaceCtx(t, newRequestAs(pat.UserID, "POST", "/api/chat/private/wake", map[string]string{"key": key}))
		return req.WithContext(middleware.WithPersonalAccessToken(middleware.WithPrincipal(req.Context(), middleware.Principal{UserID: pat.UserID, CredentialType: middleware.CredentialPAT}), pat))
	}
	taskReq := func(task string) *http.Request {
		req := withChatTestWorkspaceCtx(t, newRequest("GET", "/api/chat/private/identity", nil))
		return req.WithContext(middleware.WithPrincipal(req.Context(), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID, AgentID: agent, TaskID: task}))
	}
	call := func(fn http.HandlerFunc, req *http.Request, code int, out any) {
		t.Helper()
		w := httptest.NewRecorder()
		fn(w, req)
		if w.Code != code {
			t.Fatalf("got %d want %d: %s", w.Code, code, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	wake := testHandler.PrivateChatWake
	identity := testHandler.PrivateChatIdentity
	source := testHandler.PrivateChatSource
	t.Setenv(privatechat.Env, "")
	call(wake, serviceReq("one"), 403, nil)
	t.Setenv(privatechat.Env, string(config))
	for _, client := range []string{"", auth.SessionClientLoginToken, auth.SessionClientHandoff, auth.SessionClientCLICode} {
		if privateLogin(middleware.WithPrincipal(ctx, middleware.Principal{CredentialType: middleware.CredentialSessionCookie, Client: client, UserID: testUserID}), testUserID) {
			t.Fatal("accepted ambiguous login")
		}
	}
	forged := serviceReq("one")
	forged = forged.WithContext(middleware.WithPersonalAccessToken(forged.Context(), middleware.PATAuth{UserID: pat.UserID, TokenID: uuid.NewString()}))
	call(wake, forged, 403, nil)
	call(source, forged, 403, nil)
	call(identity, serviceReq("one"), 403, nil)
	call(wake, taskReq(uuid.NewString()), 403, nil)
	call(source, taskReq(uuid.NewString()), 403, nil)
	call(wake, serviceReq(" "), 400, nil)
	call(source, serviceReq("one"), 400, nil)

	// The first two requests race before the dedicated session exists.
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		req := serviceReq("one")
		go func() { w := httptest.NewRecorder(); wake(w, req); results <- w }()
	}
	var first, repeated privateWakeResult
	for _, v := range []*privateWakeResult{&first, &repeated} {
		w := <-results
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), v) != nil {
			t.Fatalf("wake: %d %s", w.Code, w.Body)
		}
	}
	if first.Task == "" || first.Task != repeated.Task || first.Replay == repeated.Replay || first.Session != b.Session().String() {
		t.Fatal("non-idempotent wake")
	}
	msg, err := testHandler.Queries.GetChatWakeupInputForTask(ctx, parseUUID(first.Task))
	if err != nil || msg.Content != b.Instruction {
		t.Fatalf("unexpected input %v", err)
	}
	call(identity, taskReq(first.Task), 403, nil)
	queued, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(first.Task))
	if err != nil {
		t.Fatal(err)
	}
	if err := testHandler.chatWakeups().CheckClaim(ctx, queued); err != nil {
		t.Fatal(err)
	}
	t.Setenv(privatechat.Env, "")
	if err := testHandler.chatWakeups().CheckClaim(ctx, queued); err == nil {
		t.Fatal("disabled claim")
	}
	t.Setenv(privatechat.Env, string(config))
	markTaskRunning(t, ctx, first.Task)
	var ids map[string]string
	call(identity, taskReq(first.Task), 200, &ids)
	if len(ids) != 5 || ids["owner_id"] != testUserID || ids["agent_id"] != agent || ids["workspace_id"] != testWorkspaceID || ids["session_id"] != first.Session || ids["task_id"] != first.Task {
		t.Fatal(ids)
	}
	call(wake, taskReq(first.Task), 403, nil)
	complete := func(task, output string) {
		if _, err := testHandler.TaskService.CompleteTask(ctx, parseUUID(task), completeResult(t, output), "", "", "", false, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	dbfx.Exec(t, `INSERT INTO chat_message(chat_session_id,task_id,role,content) VALUES($1,$2,'user','unverified sibling')`, first.Session, first.Task)
	call(identity, taskReq(first.Task), 403, nil)
	complete(first.Task, "MULTICA_PRIVATE_SILENT")
	call(identity, taskReq(first.Task), 403, nil)
	if len(assistantRows(t, ctx, first.Session)) != 0 {
		t.Fatal("visible silent turn")
	}
	call(wake, serviceReq("one"), 200, &repeated)
	if repeated.Task != first.Task || !repeated.Replay {
		t.Fatal("lost silent receipt")
	}
	var second privateWakeResult
	call(wake, serviceReq("two"), 200, &second)
	if second.Session != first.Session || second.Task == first.Task {
		t.Fatal("wrong session")
	}
	markTaskRunning(t, ctx, second.Task)
	complete(second.Task, "A new item")
	if len(assistantRows(t, ctx, first.Session)) != 1 {
		t.Fatal("missing reply")
	}

	otherAgent := createHandlerTestAgent(t, "Other direct agent", []byte("[]"))
	other := createHandlerTestChatSession(t, otherAgent)
	send := func(sid, body string, cred middleware.CredentialType) string {
		req := withChatTestWorkspaceCtx(t, withURLParam(newRequest("POST", "/messages", map[string]string{"content": body}), "sessionId", sid))
		req = req.WithContext(middleware.WithPrincipal(req.Context(), middleware.Principal{CredentialType: cred, Client: auth.SessionClientLogin, UserID: testUserID}))
		var out SendChatMessageResponse
		call(testHandler.SendChatMessage, req, 201, &out)
		return out.TaskID
	}
	human := send(other, "Native", middleware.CredentialSessionCookie)
	markTaskRunning(t, ctx, human)
	call(identity, taskReq(human), 403, nil)
	complete(human, "Answer")
	bot := send(other, "Machine", middleware.CredentialPAT)
	markTaskRunning(t, ctx, bot)
	complete(bot, "Automated")
	follow := send(first.Session, "Follow-up", middleware.CredentialSessionCookie)
	markTaskRunning(t, ctx, follow)
	call(identity, taskReq(follow), 200, &ids)
	read := func(req *http.Request, since, until time.Time) []privateMessage {
		q := url.Values{"since": {since.Format(time.RFC3339Nano)}, "until": {until.Format(time.RFC3339Nano)}}
		req.URL.RawQuery = q.Encode()
		var out struct {
			Messages []privateMessage `json:"messages"`
		}
		call(source, req, 200, &out)
		if out.Messages == nil {
			t.Fatal("missing messages")
		}
		return out.Messages
	}
	start, end := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	rows := read(taskReq(follow), start, end)
	if len(rows) != 4 || rows[0].Text != "A new item" || rows[1].Text != "Native" || rows[2].Text != "Answer" || rows[3].Text != "Follow-up" {
		t.Fatalf("source: %+v", rows)
	}
	if got := read(serviceReq("read"), rows[1].TS, rows[2].TS); len(got) != 1 || got[0].ID != rows[1].ID || got[0].Role != "user" || got[0].Agent.String() != otherAgent {
		t.Fatal(got)
	}
	if got := read(serviceReq("read"), end, end); len(got) != 0 {
		t.Fatal(got)
	}
	dbfx.Exec(t, "UPDATE chat_message SET content='changed' WHERE id=$1", rows[1].ID)
	if got := read(serviceReq("read"), start, end); len(got) != 2 {
		t.Fatal("unverified edit", got)
	}
}
