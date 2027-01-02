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
	call(testHandler.ExportBoundChatHighlights, serviceReq("one"), 403, nil)
	t.Setenv(privatechat.Env, string(config))
	call(testHandler.ExportBoundChatHighlights, taskReq(uuid.NewString()), 403, nil)
	var export struct {
		User string `json:"user_id"`
	}
	call(testHandler.ExportBoundChatHighlights, serviceReq("one"), 200, &export)
	if export.User != testUserID {
		t.Fatal("unexpected export owner")
	}
	user, err := testHandler.Queries.GetUser(ctx, b.Owner)
	if err != nil {
		t.Fatal(err)
	}
	assertClient := func(token, want string) {
		t.Helper()
		claims, err := auth.ParseSessionToken(token)
		if err != nil || claims[auth.SessionClientClaim] != want || claims["sub"] != testUserID {
			t.Fatalf("unexpected signed session channel, want %s", want)
		}
	}
	desktopReq := newRequest("POST", "/auth/verify-code?desktop=1", nil)
	cookie, body, err := testHandler.issueLoginSessions(desktopReq, user)
	if err != nil {
		t.Fatal(err)
	}
	assertClient(cookie, auth.SessionClientLogin)
	assertClient(body, auth.SessionClientDesktop)
	desktopToken := body
	t.Setenv(privatechat.Env, "")
	_, body, err = testHandler.issueLoginSessions(desktopReq, user)
	if err != nil {
		t.Fatal(err)
	}
	assertClient(body, auth.SessionClientLoginToken)
	t.Setenv(privatechat.Env, string(config))
	for _, tc := range []struct {
		token string
		want  bool
	}{{desktopToken, true}, {body, false}, {cookie, false}} {
		req := newRequest("POST", "/messages?desktop=1", nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("X-Client-Platform", "desktop")
		handler := middleware.Auth(testHandler.Queries, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if privateLogin(r.Context(), testUserID) != tc.want {
				t.Fatal("incorrect login classification")
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		call(handler.ServeHTTP, req, http.StatusNoContent, nil)
	}
	for _, tc := range []struct {
		cred         middleware.CredentialType
		client, want string
	}{
		{middleware.CredentialSessionCookie, auth.SessionClientLogin, auth.SessionClientDesktop},
		{middleware.CredentialSessionCookie, auth.SessionClientHandoff, auth.SessionClientHandoff},
		{middleware.CredentialSessionBearer, auth.SessionClientLogin, auth.SessionClientHandoff},
		{middleware.CredentialSessionBearer, auth.SessionClientDesktop, auth.SessionClientHandoff},
		{middleware.CredentialSessionBearer, auth.SessionClientLoginToken, auth.SessionClientHandoff},
		{middleware.CredentialSessionBearer, auth.SessionClientCLICode, auth.SessionClientHandoff},
	} {
		req := newRequest("POST", "/api/cli-token?desktop=1", nil)
		req.Header.Set("X-Client-Platform", "desktop")
		req = req.WithContext(middleware.WithPrincipal(req.Context(), middleware.Principal{CredentialType: tc.cred, Client: tc.client, UserID: testUserID}))
		var grant struct {
			Token string `json:"token"`
		}
		call(testHandler.IssueCliToken, req, 200, &grant)
		assertClient(grant.Token, tc.want)
	}
	for _, client := range []string{"", auth.SessionClientLoginToken, auth.SessionClientHandoff, auth.SessionClientCLICode} {
		if privateLogin(middleware.WithPrincipal(ctx, middleware.Principal{CredentialType: middleware.CredentialSessionBearer, Client: client, UserID: testUserID}), testUserID) {
			t.Fatal("accepted ambiguous bearer")
		}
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
	send := func(sid, body string, cred middleware.CredentialType, client string) string {
		req := withChatTestWorkspaceCtx(t, withURLParam(newRequest("POST", "/messages", map[string]string{"content": body}), "sessionId", sid))
		req = req.WithContext(middleware.WithPrincipal(req.Context(), middleware.Principal{CredentialType: cred, Client: client, UserID: testUserID}))
		var out SendChatMessageResponse
		call(testHandler.SendChatMessage, req, 201, &out)
		return out.TaskID
	}
	human := send(other, "Native", middleware.CredentialSessionBearer, auth.SessionClientDesktop)
	markTaskRunning(t, ctx, human)
	call(identity, taskReq(human), 403, nil)
	complete(human, "Answer")
	bot := send(other, "Machine", middleware.CredentialPAT, "")
	markTaskRunning(t, ctx, bot)
	complete(bot, "Automated")
	follow := send(first.Session, "Follow-up", middleware.CredentialSessionCookie, auth.SessionClientLogin)
	markTaskRunning(t, ctx, follow)
	call(identity, taskReq(follow), 200, &ids)
	// A legacy direct send missing both a task and a proof is still
	// observable. Channel rows have no bearing on native coverage.
	dbfx.Exec(t, `INSERT INTO chat_message(chat_session_id,role,content,channel_ingested) VALUES($1,'user','unverified',false),($1,'user','forwarded',true)`, other)
	var counts map[string]privateCoverage
	read := func(req *http.Request, since, until time.Time) []privateMessage {
		q := url.Values{"since": {since.Format(time.RFC3339Nano)}, "until": {until.Format(time.RFC3339Nano)}}
		req.URL.RawQuery = q.Encode()
		var out struct {
			Messages []privateMessage  `json:"messages"`
			Coverage []privateCoverage `json:"coverage"`
		}
		call(source, req, 200, &out)
		if out.Coverage == nil {
			t.Fatal("missing coverage")
		}
		counts = make(map[string]privateCoverage)
		for _, c := range out.Coverage {
			if _, exists := counts[c.Agent.String()]; exists || c.Eligible > c.Observed {
				t.Fatal("invalid counts")
			}
			counts[c.Agent.String()] = c
		}
		if out.Messages == nil {
			t.Fatal("missing messages")
		}
		return out.Messages
	}
	start, end := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	rows := read(taskReq(follow), start, end)
	for _, id := range []string{agent, otherAgent} {
		if c := counts[id]; c.Observed != 2 || c.Eligible != 1 {
			t.Fatalf("expected 2 observed and 1 eligible: %+v", c)
		}
	}
	if len(rows) != 4 || rows[0].Text != "A new item" || rows[1].Text != "Native" || rows[2].Text != "Answer" || rows[3].Text != "Follow-up" {
		t.Fatalf("source: %+v", rows)
	}
	if got := read(serviceReq("read"), rows[1].TS, rows[2].TS); len(got) != 1 || got[0].ID != rows[1].ID || got[0].Role != "user" || got[0].Agent.String() != otherAgent {
		t.Fatal(got)
	}
	if got := read(serviceReq("read"), end, end); len(got) != 0 || len(counts) != 0 {
		t.Fatal(got)
	}
	dbfx.Exec(t, "UPDATE chat_message SET content='changed' WHERE id=$1", rows[1].ID)
	if got := read(serviceReq("read"), start, end); len(got) != 2 || counts[otherAgent].Observed != 2 || counts[otherAgent].Eligible != 0 {
		t.Fatal("unverified edit", got)
	}
}
