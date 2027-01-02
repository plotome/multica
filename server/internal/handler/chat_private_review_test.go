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
	daemonID := uuid.NewString()
	rt := dbfx.Runtime(t, "Review", testutil.Cols{"runtime_mode": "local", "daemon_id": daemonID, "provider": "codex"})
	agent := dbfx.Agent(t, "Review", rt, testutil.Cols{"runtime_mode": "local"})
	b := privatechat.Binding{Owner: parseUUID(testUserID), Workspace: parseUUID(testWorkspaceID), Agent: parseUUID(agent), Service: parseUUID(uuid.NewString()), Token: parseUUID(uuid.NewString()), Instruction: "Review pending items"}
	data, _ := json.Marshal(b)
	t.Setenv(privatechat.Env, string(data))
	t.Cleanup(func() { testPool.Exec(ctx, testutil.DeleteChatSessionByID, b.Session().String()) })
	request := func(key, after string, repair ...string) *http.Request {
		body := map[string]string{"key": key}
		if after != "" {
			body["resume_after"] = after
		}
		if len(repair) > 0 {
			body["repair_after"] = repair[0]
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
	claim := func(id string, enabled bool, v2 ...bool) bool {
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
		if len(v2) > 0 {
			r.Header.Set("X-Client-Capabilities", "private-review-v1,private-repair-v2")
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
	// A continuation produced by this server is never a legacy repair target.
	modern := func(key, tID string, repair ...string) *http.Request {
		r := request(key, tID, repair...)
		r.Header.Set("X-Private-Review", "private-repair-v2")
		return r
	}
	check := func(r *http.Request, status int) privateWakeResult {
		t.Helper()
		w := httptest.NewRecorder()
		testHandler.PrivateChatWake(w, r)
		var got privateWakeResult
		if w.Code != status || (status == 200 && json.Unmarshal(w.Body.Bytes(), &got) != nil) {
			t.Fatalf("repair got %d, want %d", w.Code, status)
		}
		return got
	}
	replayReview := func() privateWakeResult { return check(modern("quiet", root.Task), 200) }
	repairRequest := func() *http.Request { return modern("quiet", root.Task, review.Task) }
	dbfx.Exec(t, `UPDATE agent_runtime SET metadata='{"capabilities":["private-review-v1","private-repair-v2"]}' WHERE id=$1`, rt)
	if replayReview().RepairReady {
		t.Fatal("non-legacy review eligible")
	}
	check(repairRequest(), 409)
	// Recreate the exact pre-upgrade task metadata and receipt pair.
	dbfx.Exec(t, `UPDATE agent_task_queue SET context=context-'private_review_version',force_fresh_session=false WHERE id=$1`, review.Task)
	if wake("quiet", root.Task, 200).RepairReady {
		t.Fatal("legacy CLI advertised repair")
	}
	check(request("quiet", root.Task, review.Task), 400)
	check(modern("quiet", "", review.Task), 400)
	check(modern("quiet", review.Task, root.Task), 409)
	check(modern("first", root.Task, review.Task), 409)
	check(modern("quiet", root.Task, uuid.NewString()), 409)
	dbfx.Exec(t, `UPDATE agent_runtime SET metadata='{"capabilities":["private-review-v1"]}' WHERE id=$1`, rt)
	if replayReview().RepairReady {
		t.Fatal("legacy runtime eligible")
	}
	check(repairRequest(), 409)
	dbfx.Exec(t, `UPDATE agent_runtime SET metadata='{"capabilities":["private-review-v1","private-repair-v2"]}' WHERE id=$1`, rt)
	if got := replayReview(); !got.RepairReady || got.Trace != "" || got.Task != review.Task {
		t.Fatal("missing readiness or invented historical evidence", got)
	}
	for range 2 {
		r := repairRequest()
		go func() { w := httptest.NewRecorder(); testHandler.PrivateChatWake(w, r); results <- w }()
	}
	var fix, duplicate privateWakeResult
	for _, out := range []*privateWakeResult{&fix, &duplicate} {
		w := <-results
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), out) != nil || out.ReviewOf != root.Task || out.RepairOf != review.Task || out.Task == review.Task || out.Task == root.Task || out.RepairReady || out.Ready {
			t.Fatal("bad repair receipt", w.Code)
		}
	}
	if fix.Task != duplicate.Task || fix.Replay == duplicate.Replay || replayReview().RepairReady {
		t.Fatal("duplicate repair")
	}
	if claim(fix.Task, true) || !claim(fix.Task, true, true) {
		t.Fatal("incorrect repair claim negotiation")
	}
	markTaskRunning(t, ctx, fix.Task)
	repairIdentity := func(status int) {
		r := withChatTestWorkspaceCtx(t, newRequest("GET", "/api/chat/private/identity", nil))
		r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID, AgentID: agent, TaskID: fix.Task}))
		w := httptest.NewRecorder()
		testHandler.PrivateChatIdentity(w, r)
		var ids map[string]string
		if w.Code != status || (status == 200 && (json.Unmarshal(w.Body.Bytes(), &ids) != nil || len(ids) != 7 || ids["repair_of"] != review.Task || ids["review_of"] != root.Task || ids["task_id"] != fix.Task)) {
			t.Fatal("repair identity", w.Code)
		}
	}
	repairIdentity(200)
	for _, actor := range []string{"private_wake", "private_review", "private_repair"} {
		dbfx.Exec(t, `UPDATE chat_submission_receipt SET request_fingerprint='bad' WHERE chat_session_id=$1 AND actor_type=$2 AND request_fingerprint=$3`, root.Session, actor, sum)
		repairIdentity(403)
		check(repairRequest(), 409)
		dbfx.Exec(t, `UPDATE chat_submission_receipt SET request_fingerprint=$3 WHERE chat_session_id=$1 AND actor_type=$2 AND request_fingerprint='bad'`, root.Session, actor, sum)
	}
	repairIdentity(200)
	delivery := uuid.NewString()
	dbfx.Exec(t, "INSERT INTO task_token(id,token_hash,task_id,user_id,workspace_id,agent_id,expires_at) VALUES($1,$2,$3,$4,$5,$6,now()+interval '1 hour')", delivery, uuid.NewString(), fix.Task, testUserID, testWorkspaceID, agent)
	report := func(stage string, status int) {
		r := newDaemonTokenRequest("POST", "/", map[string]string{"claim": delivery, "stage": stage}, testWorkspaceID, daemonID)
		r.Header.Set("X-Client-Capabilities", "private-review-v1,private-repair-v2")
		testutil.Call(t, testHandler.ReportPrivateReviewTrace, testutil.WithURLParams(r, "taskId", fix.Task)).Want(status)
	}
	real := delivery
	delivery = uuid.NewString()
	report("returned", 403)
	dbfx.Exec(t, "INSERT INTO task_token(id,token_hash,task_id,user_id,workspace_id,agent_id,expires_at,created_at) VALUES($1,$2,$3,$4,$5,$6,now()+interval '1 hour',now()-interval '1 hour')", delivery, uuid.NewString(), fix.Task, testUserID, testWorkspaceID, agent)
	report("failed", 403)
	delivery = real
	report("private text", 400)
	report("started", 204)
	if got := check(repairRequest(), 200); got.Trace != "started" || !got.Replay {
		t.Fatal("missing start")
	}
	report("returned", 204)
	if _, err := testHandler.TaskService.CompleteTask(ctx, parseUUID(fix.Task), completeResult(t, "never deliver"), "", "", "", false, "", ""); err != nil {
		t.Fatal(err)
	}
	report("failed", 403)
	if len(assistantRows(t, ctx, root.Session)) != 1 {
		t.Fatal("repair published output")
	}
	check(modern("quiet", root.Task, fix.Task), 409)
	check(modern("quiet", review.Task, fix.Task), 409)
	wake("later", "", 200)
	if got := check(repairRequest(), 200); got.Task != fix.Task || !got.Replay || got.Trace != "returned" {
		t.Fatal("lost repair receipt")
	}
	if got := replayReview(); got.Trace != "" || got.RepairReady {
		t.Fatal("trace crossed receipt boundary")
	}
	if got := wake("quiet", root.Task, 200); !got.Replay || got.Task != review.Task {
		t.Fatal("lost review receipt")
	}
}
