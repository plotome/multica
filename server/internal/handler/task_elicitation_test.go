package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const handlerApproval = `{"threadId":"thread","turnId":"turn","serverName":"cua_repl","mode":"form","message":"Allow Fixture?","requestedSchema":{"type":"object","properties":{}},"_meta":{"codex_approval_kind":"mcp_tool_call","connector_id":"computer-use","tool_name":"get_app_state","riskLevel":"high","subtitle":"Review application access","tool_params":{"app":"fixture.app"},"persist":["session"]}}`
const handlerOriginApproval = `{"threadId":"thread","turnId":"turn","serverName":"cua_repl","mode":"form","message":"Allow site?","requestedSchema":{"type":"object","properties":{}},"_meta":{"codex_approval_kind":"mcp_tool_call","connector_id":"browser-use","tool_name":"access_browser_origin","origin":"https://multica.ploto.cc"}}`

func TestBrowserOriginGrantRequiresOwnerAndExactSubject(t *testing.T) {
	t.Setenv("COMPUTER_USE_APPROVAL_TTL", "1h")
	f := newSupplementFixture(t, "codex", "running", false)
	dbfx.Cleanup(t, `DELETE FROM task_elicitation WHERE task_id=$1`, f.taskID)
	create := func(raw string, want int) taskElicitationResponse {
		t.Helper()
		var result taskElicitationResponse
		req := withURLParam(newOwnerDaemonRequest("POST", "/", map[string]any{"id": uuid.NewString(), "request": json.RawMessage(raw)}), "taskId", f.taskID)
		testutil.Call(t, testHandler.CreateTaskElicitation, req).Want(want).JSON(&result)
		return result
	}
	first := create(handlerOriginApproval, 201)
	if first.Approval == nil || first.Approval.App != "https://multica.ploto.cc" {
		t.Fatalf("origin was not forwarded: %+v", first)
	}
	wrongActor := approvalHumanRequest(f.taskID, first.ID, "once")
	wrongActor.Header.Set("X-User-ID", uuid.NewString())
	testutil.Call(t, testHandler.RespondTaskElicitation, wrongActor).Want(403)
	testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(f.taskID, first.ID, "always")).Want(400)
	testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(f.taskID, first.ID, "once")).Want(200)
	for _, raw := range []string{
		strings.Replace(handlerOriginApproval, `https://multica.ploto.cc`, `https://other.ploto.cc`, 1),
		strings.Replace(handlerOriginApproval, `"connector_id":"browser-use","tool_name":"access_browser_origin","origin":"https://multica.ploto.cc"`, `"connector_id":"computer-use","tool_params":{"app":"https://multica.ploto.cc"}`, 1),
	} {
		result := create(raw, 201)
		if result.Approval == nil || len(result.Response) != 0 {
			t.Fatalf("cross-subject grant: %+v", result)
		}
	}
	result := create(handlerOriginApproval, 200)
	assertJSONEqual(t, result.Response, `{"action":"accept","content":{}}`)
	result = create(handlerOriginApproval, 201)
	if result.Approval == nil || len(result.Response) != 0 {
		t.Fatalf("reused one-shot grant: %+v", result)
	}
}

func newApprovalFixture(t *testing.T) (supplementFixture, string) {
	t.Helper()
	t.Setenv("COMPUTER_USE_APPROVAL_TTL", "1h")
	f := newSupplementFixture(t, "codex", "running", false)
	id := uuid.NewString()
	dbfx.Cleanup(t, `DELETE FROM task_elicitation WHERE task_id=$1`, f.taskID)
	req := withURLParam(newOwnerDaemonRequest("POST", "/", map[string]any{"id": id, "request": json.RawMessage(handlerApproval)}), "taskId", f.taskID)
	testutil.Call(t, testHandler.CreateTaskElicitation, req).Want(201)
	return f, id
}
func approvalHumanRequest(taskID, id, choice string) *http.Request {
	req := withURLParams(newRequest("POST", "/", map[string]string{"choice": choice}), "taskId", taskID, "requestId", id)
	return req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, db.Member{}))
}
func TestTaskElicitationOwnerOnlyReplayAndScope(t *testing.T) {
	f, id := newApprovalFixture(t)
	req := approvalHumanRequest(f.taskID, id, "once")
	req.Header.Set("X-Actor-Source", "task_token")
	testutil.Call(t, testHandler.RespondTaskElicitation, req).Want(403)
	req = approvalHumanRequest(f.taskID, id, "once")
	req.Header.Set("X-User-ID", uuid.NewString())
	testutil.Call(t, testHandler.RespondTaskElicitation, req).Want(403)
	req = approvalHumanRequest(f.taskID, id, "once")
	req = req.WithContext(middleware.SetMemberContext(req.Context(), uuid.NewString(), db.Member{}))
	testutil.Call(t, testHandler.RespondTaskElicitation, req).Want(404)
	testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(f.taskID, id, "always")).Want(400)
	testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(f.taskID, id, "session")).Want(200)
	testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(f.taskID, id, "once")).Want(409)
	var response taskElicitationResponse
	testutil.Call(t, testHandler.GetTaskElicitation, withURLParams(newOwnerDaemonRequest("GET", "/", nil), "taskId", f.taskID, "requestId", id)).Want(200).JSON(&response)
	assertJSONEqual(t, response.Request, handlerApproval)
	assertJSONEqual(t, response.Response, `{"action":"accept","content":{},"_meta":{"persist":"session"}}`)
	other := newSupplementFixture(t, "claude", "running", false)
	testutil.Call(t, testHandler.GetTaskElicitation, withURLParams(newOwnerDaemonRequest("GET", "/", nil), "taskId", other.taskID, "requestId", id)).Want(410)
	testutil.Call(t, testHandler.GetTaskElicitation, withURLParams(newDaemonTokenRequest("GET", "/", nil, testWorkspaceID, "different-device"), "taskId", f.taskID, "requestId", id)).Want(404)
}
func TestTaskElicitationSurvivesTerminalAndConsumesOnce(t *testing.T) {
	f, id := newApprovalFixture(t)
	if w := completeTaskViaHandler(t, f.taskID, "done"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(f.taskID, id, "once")).Want(200)
	retry := dbfx.Task(t, f.agentID, testutil.Cols{"status": "running", "issue_id": f.issueID, "runtime_id": f.runtimeID})
	dbfx.Cleanup(t, `DELETE FROM task_elicitation WHERE task_id=$1`, retry)
	create := func() taskElicitationResponse {
		t.Helper()
		var response taskElicitationResponse
		req := withURLParam(newOwnerDaemonRequest("POST", "/", map[string]any{"id": uuid.NewString(), "request": json.RawMessage(handlerApproval)}), "taskId", retry)
		w := testutil.Call(t, testHandler.CreateTaskElicitation, req)
		w.JSON(&response)
		return response
	}
	first := create()
	assertJSONEqual(t, first.Response, `{"action":"accept","content":{}}`)
	second := create()
	if second.Approval == nil || second.Approval.Code != "computer_use_approval_required" {
		t.Fatalf("reused once: %+v", second)
	}
}

func TestTaskElicitationExpiryAndDenialNeverGrant(t *testing.T) {
	for _, mode := range []string{"expired", "declined", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			f, id := newApprovalFixture(t)
			if mode == "expired" {
				dbfx.Exec(t, `UPDATE task_elicitation SET expires_at=now()-interval '1 second' WHERE id=$1`, id)
			} else {
				choice := "decline"
				if mode == "cancelled" {
					choice = "cancel"
				}
				testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(f.taskID, id, choice)).Want(200)
			}
			var result taskElicitationResponse
			req := withURLParam(newOwnerDaemonRequest("POST", "/", map[string]any{"id": uuid.NewString(), "request": json.RawMessage(handlerApproval)}), "taskId", f.taskID)
			testutil.Call(t, testHandler.CreateTaskElicitation, req).Want(201).JSON(&result)
			if result.Approval == nil || result.Approval.Code == "computer_use_approval_required" || len(result.Response) > 0 {
				t.Fatalf("unexpected grant %+v", result)
			}
			testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(f.taskID, id, "once")).Want(409)
		})
	}
}

func TestWorkspaceDeleteRemovesTaskElicitationsAndPreservesNeighbor(t *testing.T) {
	f := newWorkspaceDeletePathFixture(t, "elicitations")
	dbfx.Cleanup(t, `DELETE FROM task_elicitation WHERE workspace_id = ANY($1::uuid[])`, []string{f.victimID, f.neighbourID})
	// Cover each task ownership path, an orphan owned by the workspace, and
	// an approval belonging entirely to the neighboring workspace.
	for _, row := range []struct{ task, workspace string }{
		{f.taskViaAgent, f.neighbourID},
		{f.taskViaIssue, f.neighbourID},
		{f.taskViaRuntime, f.neighbourID},
		{uuid.NewString(), f.victimID},
		{f.neighbourTask, f.neighbourID},
	} {
		dbfx.Exec(t, `INSERT INTO task_elicitation (id, task_id, workspace_id, request, status)
VALUES (gen_random_uuid(), $1, $2, '{}'::jsonb, 'pending')`, row.task, row.workspace)
	}
	req := withURLParam(newRequest(http.MethodDelete, "/api/workspaces/"+f.victimID, nil), "id", f.victimID)
	testutil.Call(t, testHandler.DeleteWorkspace, req).Want(http.StatusNoContent)
	if n := dbfx.Count(t, `SELECT count(*) FROM task_elicitation WHERE workspace_id = $1 OR task_id = ANY($2::uuid[])`,
		f.victimID, []string{f.taskViaAgent, f.taskViaIssue, f.taskViaRuntime}); n != 0 {
		t.Fatalf("deleted workspace retained %d application approvals", n)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM task_elicitation WHERE task_id = $1`, f.neighbourTask); n != 1 {
		t.Fatalf("neighbor retained %d approvals, want 1", n)
	}
}

func TestTaskElicitationCardServiceRequiresOwnerReceiptAndRejectsTaskToken(t *testing.T) {
	projectID := dbfx.Project(t, "Private approval fixture", testutil.Cols{"visibility": "private"})
	addProjectMemberRow(t, projectID, testUserID)
	f, id := newApprovalFixture(t)
	serviceID := uuid.NewString()
	t.Setenv("COMPUTER_USE_CARD_SERVICE_USER_ID", serviceID)
	t.Setenv("COMPUTER_USE_CARD_SECRET", "fixture-secret")
	receipt := protocol.CardApprovalReceipt{DecisionID: "P-1", OwnerID: testUserID, IssueID: f.issueID, TaskID: f.taskID, RequestID: id, Choice: "once", ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	mac := hmac.New(sha256.New, []byte("fixture-secret"))
	mac.Write([]byte(strings.Join([]string{receipt.DecisionID, receipt.OwnerID, receipt.IssueID, receipt.TaskID, receipt.RequestID, receipt.Choice, receipt.ExpiresAt}, "\n")))
	receipt.Signature = hex.EncodeToString(mac.Sum(nil))
	request := func(r *protocol.CardApprovalReceipt) *http.Request {
		req := withURLParams(newRequest("POST", "/", map[string]any{"choice": "once", "card_receipt": r}), "taskId", f.taskID, "requestId", id)
		req.Header.Set("X-User-ID", serviceID)
		return req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, db.Member{}))
	}
	testutil.Call(t, testHandler.RespondTaskElicitation, request(nil)).Want(403)
	forged := receipt
	forged.RequestID = uuid.NewString()
	testutil.Call(t, testHandler.RespondTaskElicitation, request(&forged)).Want(403)
	machine := request(&receipt)
	machine.Header.Set("X-Actor-Source", "task_token")
	testutil.Call(t, testHandler.RespondTaskElicitation, machine).Want(403)
	// The service is outside the private project; the signed owner is inside.
	dbfx.Exec(t, `UPDATE issue SET project_id=$1 WHERE id=$2`, projectID, f.issueID)
	testutil.Call(t, testHandler.RespondTaskElicitation, request(&receipt)).Want(200)
	testutil.Call(t, testHandler.RespondTaskElicitation, request(&receipt)).Want(409)
	removeProjectMemberRow(t, projectID, testUserID)
	// Device ownership and a valid service receipt cannot bypass project
	// visibility after the human owner loses access.
	testutil.Call(t, testHandler.RespondTaskElicitation, request(&receipt)).Want(404)
	testutil.Call(t, testHandler.ListTaskElicitations, approvalHumanRequest(f.taskID, id, "once")).Want(404)
}

func TestTaskElicitationConcurrentConsumptionIsSingleUse(t *testing.T) {
	f, id := newApprovalFixture(t)
	testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(f.taskID, id, "once")).Want(200)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := testHandler.Queries.ConsumeTaskElicitation(t.Context(), db.ConsumeTaskElicitationParams{TaskID: parseUUID(f.taskID), WorkspaceID: parseUUID(testWorkspaceID), App: "app:fixture.app", OfferedScopes: []byte(`[]`)})
			results <- err
		}()
	}
	granted := 0
	for range 2 {
		if err := <-results; err == nil {
			granted++
		} else if !isNotFound(err) {
			t.Fatal(err)
		}
	}
	if granted != 1 {
		t.Fatalf("grants=%d", granted)
	}
}

// A direct chat has no issue; its grant is bound to the chat session instead.
func TestTaskElicitationDirectChatGrantBindsToSession(t *testing.T) {
	t.Setenv("COMPUTER_USE_APPROVAL_TTL", "1h")
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID := dbfx.Runtime(t, "elicitation-chat", testutil.Cols{"provider": "codex"})
	agentID := dbfx.Agent(t, "Elicitation chat", runtimeID)
	session := dbfx.ChatSession(t, agentID)
	chatTask := func(sessionID any) string {
		t.Helper()
		id := dbfx.Task(t, agentID, testutil.Cols{"status": "running", "started_at": testutil.Raw("now()"), "runtime_id": runtimeID, "chat_session_id": sessionID})
		dbfx.Cleanup(t, `DELETE FROM task_elicitation WHERE task_id=$1`, id)
		return id
	}
	create := func(taskID string, want int) taskElicitationResponse {
		t.Helper()
		var result taskElicitationResponse
		req := withURLParam(newOwnerDaemonRequest("POST", "/", map[string]any{"id": uuid.NewString(), "request": json.RawMessage(handlerApproval)}), "taskId", taskID)
		testutil.Call(t, testHandler.CreateTaskElicitation, req).Want(want).JSON(&result)
		return result
	}

	original := chatTask(session)
	first := create(original, 201)
	if first.Approval == nil || first.Approval.Code != "computer_use_approval_required" || first.Approval.ChatSessionID != session || first.Approval.IssueID != "" {
		t.Fatalf("chat approval not addressable: %+v", first.Approval)
	}
	var pending []taskElicitationResponse
	list := withURLParam(newRequest("GET", "/", nil), "taskId", original)
	list = list.WithContext(middleware.SetMemberContext(list.Context(), testWorkspaceID, db.Member{}))
	testutil.Call(t, testHandler.ListTaskElicitations, list).Want(200).JSON(&pending)
	if len(pending) != 1 || pending[0].ID != first.ID {
		t.Fatalf("owner cannot see chat approval: %+v", pending)
	}
	if w := completeTaskViaHandler(t, original, "done"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	stranger := approvalHumanRequest(original, first.ID, "once")
	stranger.Header.Set("X-User-ID", uuid.NewString())
	testutil.Call(t, testHandler.RespondTaskElicitation, stranger).Want(404)
	// Two clicks race for the same pending row. Exactly one may commit
	// a receipt and a new task, even when the original run is terminal.
	start := make(chan struct{})
	codes := make(chan int, 2)
	for range 2 {
		req := approvalHumanRequest(original, first.ID, "once")
		go func() {
			<-start
			rec := httptest.NewRecorder()
			testHandler.RespondTaskElicitation(rec, req)
			codes <- rec.Code
		}()
	}
	close(start)
	counts := map[int]int{}
	counts[<-codes]++
	counts[<-codes]++
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatalf("response codes: %v", counts)
	}
	var receipts, continuations int
	err := testPool.QueryRow(t.Context(), `SELECT
      (SELECT count(*) FROM chat_message WHERE chat_session_id=$1 AND role='user' AND content LIKE '%fixture.app%'),
      (SELECT count(*) FROM agent_task_queue WHERE chat_session_id=$1 AND id<>$2)`, session, original).Scan(&receipts, &continuations)
	if err != nil || receipts != 1 || continuations != 1 {
		t.Fatalf("receipts=%d continuations=%d err=%v", receipts, continuations, err)
	}

	otherSession := chatTask(dbfx.ChatSession(t, agentID))
	if result := create(otherSession, 201); result.Approval == nil || len(result.Response) != 0 {
		t.Fatalf("grant crossed chat sessions: %+v", result)
	}
	resumed := chatTask(session)
	assertJSONEqual(t, create(resumed, 200).Response, `{"action":"accept","content":{}}`)
	if again := create(chatTask(session), 201); again.Approval == nil || len(again.Response) != 0 {
		t.Fatalf("reused one-shot chat grant: %+v", again)
	}

}

// A pending chat approval stays listed for the session after newer runs, so the
// owner can still answer it from the chat; strangers never see it.
func TestChatSessionElicitationsListAcrossRuns(t *testing.T) {
	t.Setenv("COMPUTER_USE_APPROVAL_TTL", "1h")
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID := dbfx.Runtime(t, "elicitation-chat-list", testutil.Cols{"provider": "codex"})
	agentID := dbfx.Agent(t, "Elicitation chat list", runtimeID)
	session := dbfx.ChatSession(t, agentID)
	original := dbfx.Task(t, agentID, testutil.Cols{"status": "running", "started_at": testutil.Raw("now()"), "runtime_id": runtimeID, "chat_session_id": session})
	dbfx.Cleanup(t, `DELETE FROM task_elicitation WHERE task_id=$1`, original)
	var created taskElicitationResponse
	req := withURLParam(newOwnerDaemonRequest("POST", "/", map[string]any{"id": uuid.NewString(), "request": json.RawMessage(handlerApproval)}), "taskId", original)
	testutil.Call(t, testHandler.CreateTaskElicitation, req).Want(201).JSON(&created)
	if w := completeTaskViaHandler(t, original, "done"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	dbfx.Task(t, agentID, testutil.Cols{"status": "completed", "runtime_id": runtimeID, "chat_session_id": session})

	list := func(userID string, want int) []taskElicitationResponse {
		t.Helper()
		r := withURLParam(newRequest("GET", "/", nil), "sessionId", session)
		r = r.WithContext(middleware.SetMemberContext(r.Context(), testWorkspaceID, db.Member{}))
		if userID != "" {
			r.Header.Set("X-User-ID", userID)
		}
		var out []taskElicitationResponse
		w := testutil.Call(t, testHandler.ListChatSessionElicitations, r).Want(want)
		if want == 200 {
			w.JSON(&out)
		}
		return out
	}
	got := list("", 200)
	if len(got) != 1 || got[0].ID != created.ID || got[0].TaskID != original {
		t.Fatalf("pending chat approval not listed for the session: %+v", got)
	}
	list(uuid.NewString(), 403)
	machine := withURLParam(newRequest("GET", "/", nil), "sessionId", session)
	machine.Header.Set("X-Actor-Source", "task_token")
	testutil.Call(t, testHandler.ListChatSessionElicitations, machine).Want(403)

	testutil.Call(t, testHandler.RespondTaskElicitation, approvalHumanRequest(original, created.ID, "decline")).Want(200)
	if got := list("", 200); len(got) != 0 {
		t.Fatalf("answered approval still listed: %+v", got)
	}
}
