package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/privatechat"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestPrivateReviewReceipts(t *testing.T) {
	ctx := context.Background()
	rt := dbfx.Runtime(t, "Review", testutil.Cols{"runtime_mode": "local", "daemon_id": uuid.NewString(), "provider": "codex"})
	agent := dbfx.Agent(t, "Review", rt, testutil.Cols{"runtime_mode": "local"})
	b := privatechat.Binding{Owner: parseUUID(testUserID), Workspace: parseUUID(testWorkspaceID), Agent: parseUUID(agent), Service: parseUUID(uuid.NewString()), Token: parseUUID(uuid.NewString()), Instruction: "Review pending items"}
	data, _ := json.Marshal(b)
	t.Setenv(privatechat.Env, string(data))
	t.Cleanup(func() { testPool.Exec(ctx, testutil.DeleteChatSessionByID, b.Session().String()) })
	request := func(key, after string) *http.Request {
		body := map[string]string{"key": key}
		if after != "" {
			body["resume_after"] = after
		}
		req := withChatTestWorkspaceCtx(t, newRequestAs(b.Service.String(), "POST", "/api/chat/private/wake", body))
		p := middleware.Principal{UserID: b.Service.String(), CredentialType: middleware.CredentialPAT}
		return req.WithContext(middleware.WithPersonalAccessToken(middleware.WithPrincipal(req.Context(), p), middleware.PATAuth{UserID: p.UserID, TokenID: b.Token.String()}))
	}
	wake := func(key, after string, want int) privateWakeResult {
		t.Helper()
		w := httptest.NewRecorder()
		testHandler.PrivateChatWake(w, request(key, after))
		var got privateWakeResult
		if w.Code != want || (want == 200 && json.Unmarshal(w.Body.Bytes(), &got) != nil) {
			t.Fatalf("got %d want %d: %s", w.Code, want, w.Body)
		}
		return got
	}
	complete := func(id, text string) {
		t.Helper()
		markTaskRunning(t, ctx, id)
		if _, err := testHandler.TaskService.CompleteTask(ctx, parseUUID(id), completeResult(t, text), "", "", "", false, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id string, enabled bool) bool {
		t.Helper()
		task, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(id))
		if err != nil {
			t.Fatal(err)
		}
		runtime, err := testHandler.Queries.GetAgentRuntime(ctx, parseUUID(rt))
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/claim", nil)
		if enabled {
			r.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityPrivateReviewV1)
		}
		return testHandler.privateReviewClaim(r, task, runtime)
	}
	first := wake("first", "", 200)
	if first.Ready || claim(first.Task, true) {
		t.Fatal("old runtime advertised review")
	}
	complete(first.Task, "MULTICA_PRIVATE_SILENT")
	wake("first", first.Task, 409)
	dbfx.Exec(t, `UPDATE agent_runtime SET metadata='{"capabilities":["private-review-v1"]}' WHERE id=$1`, rt)
	if got := wake("first", "", 200); !got.Replay || !got.Ready || got.Task != first.Task {
		t.Fatal(got)
	}
	visible := wake("visible", "", 200)
	if !visible.Ready || !claim(visible.Task, true) || claim(visible.Task, false) {
		t.Fatal("claim was not negotiated")
	}
	wake("first", first.Task, 409)
	complete(visible.Task, "Visible")
	wake("first", first.Task, 409)
	wake("visible", visible.Task, 409)
	root := wake("quiet", "", 200)
	wake("quiet", root.Task, 409)
	complete(root.Task, "")
	wake("first", root.Task, 409)
	wake("quiet", first.Task, 409)
	wake("quiet", "invalid", 400)
	for _, p := range []middleware.Principal{
		{CredentialType: middleware.CredentialTaskToken, UserID: testUserID, AgentID: agent, TaskID: root.Task},
		{CredentialType: middleware.CredentialSessionCookie, UserID: testUserID},
		{CredentialType: middleware.CredentialPAT, UserID: b.Service.String()},
	} {
		req := request("quiet", root.Task)
		wrong := middleware.PATAuth{UserID: b.Service.String(), TokenID: uuid.NewString()}
		req = req.WithContext(middleware.WithPersonalAccessToken(middleware.WithPrincipal(req.Context(), p), wrong))
		w := httptest.NewRecorder()
		testHandler.PrivateChatWake(w, req)
		if w.Code != 403 {
			t.Fatalf("unbound recovery returned %d", w.Code)
		}
	}
	for _, state := range []string{"status='offline'", "status='online',last_seen_at=now()-interval '1 day'", "last_seen_at=now(),provider='other'"} {
		dbfx.Exec(t, "UPDATE agent_runtime SET "+state+" WHERE id=$1", rt)
		if wake("quiet", "", 200).Ready {
			t.Fatal("unavailable runtime advertised review")
		}
		wake("quiet", root.Task, 409)
	}
	dbfx.Exec(t, "UPDATE agent_runtime SET provider='codex' WHERE id=$1", rt)
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		req := request("quiet", root.Task)
		go func() { w := httptest.NewRecorder(); testHandler.PrivateChatWake(w, req); results <- w }()
	}
	var review, replay privateWakeResult
	for _, got := range []*privateWakeResult{&review, &replay} {
		w := <-results
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), got) != nil || got.ReviewOf != root.Task || got.Task == root.Task || got.Session != root.Session || got.Ready {
			t.Fatalf("review receipt %d %s", w.Code, w.Body)
		}
	}
	if review.Task != replay.Task || review.Replay == replay.Replay {
		t.Fatal("duplicate review")
	}
	if !claim(review.Task, true) || claim(review.Task, false) {
		t.Fatal("invalid review claim")
	}
	wake("quiet", review.Task, 409)
	if got := wake("quiet", "", 200); got.Task != root.Task || got.ReviewOf != "" || !got.Replay {
		t.Fatal("original receipt changed")
	}
	markTaskRunning(t, ctx, review.Task)
	req := withChatTestWorkspaceCtx(t, newRequest("GET", "/api/chat/private/identity", nil))
	req = req.WithContext(middleware.WithPrincipal(req.Context(), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID, AgentID: agent, TaskID: review.Task}))
	identity := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		testHandler.PrivateChatIdentity(w, req)
		var ids map[string]string
		if w.Code != want || (want == 200 && (json.Unmarshal(w.Body.Bytes(), &ids) != nil || ids["review_of"] != root.Task || ids["task_id"] != review.Task || len(ids) != 6)) {
			t.Fatalf("identity: %d %s", w.Code, w.Body)
		}
	}
	identity(200)
	dbfx.Exec(t, `UPDATE chat_submission_receipt SET request_fingerprint='bad' WHERE chat_session_id=$1 AND actor_type='private_review'`, root.Session)
	identity(403)
	if claim(review.Task, true) {
		t.Fatal("granted without matching receipt")
	}
	_, sum := privatechat.WakeKey("quiet")
	dbfx.Exec(t, `UPDATE chat_submission_receipt SET request_fingerprint=$2 WHERE chat_session_id=$1 AND actor_type='private_review'`, root.Session, sum)
	identity(200)
	if _, err := testHandler.TaskService.CompleteTask(ctx, parseUUID(review.Task), completeResult(t, "Must stay hidden"), "", "", "", false, "", ""); err != nil {
		t.Fatal(err)
	}
	identity(403)
	if len(assistantRows(t, ctx, root.Session)) != 1 {
		t.Fatal("review published output")
	}
	wake("later", "", 200)
	if got := wake("quiet", root.Task, 200); !got.Replay || got.Task != review.Task {
		t.Fatal("lost review receipt")
	}
}
