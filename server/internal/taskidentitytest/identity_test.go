// Keep these HTTP contract tests independent of the handler suite’s PostgreSQL setup.
package taskidentitytest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	proofOwner     = "00000000-0000-4000-8000-000000000001"
	proofAgent     = "00000000-0000-4000-8000-000000000002"
	proofTask      = "00000000-0000-4000-8000-000000000003"
	proofWorkspace = "00000000-0000-4000-8000-000000000004"
)

type proofDB struct {
	db.DBTX
	queries int
	issue   pgtype.UUID
	taskErr error
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

type proofScan func(...any)

func (scan proofScan) Scan(out ...any) error {
	scan(out...)
	return nil
}

func (q *proofDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.HasPrefix(sql, "-- name: GetTaskTokenByHash ") && args[0] == auth.HashToken("mat_test_get_me"):
		return proofScan(func(out ...any) {
			*out[2].(*pgtype.UUID) = util.MustParseUUID(proofTask)
			*out[3].(*pgtype.UUID) = util.MustParseUUID(proofAgent)
			*out[4].(*pgtype.UUID) = util.MustParseUUID(proofWorkspace)
			*out[5].(*pgtype.UUID) = util.MustParseUUID(proofOwner)
		})
	case strings.HasPrefix(sql, "-- name: GetUser ") && args[0] == util.MustParseUUID(proofOwner):
		return proofScan(func(out ...any) { *out[0].(*pgtype.UUID) = util.MustParseUUID(proofOwner) })
	case strings.HasPrefix(sql, "-- name: GetAgentTaskInWorkspace "):
		q.queries++
		if q.taskErr != nil {
			return failedRow{q.taskErr}
		}
		if args[0] == util.MustParseUUID(proofTask) && args[1] == util.MustParseUUID(proofWorkspace) {
			return proofScan(func(out ...any) {
				*out[0].(*pgtype.UUID) = util.MustParseUUID(proofTask)
				*out[1].(*pgtype.UUID) = util.MustParseUUID(proofAgent)
				*out[2].(*pgtype.UUID) = q.issue
				*out[3].(*string) = "running"
			})
		}
	}
	return failedRow{pgx.ErrNoRows}
}

func TestGetMeTaskIdentity(t *testing.T) {
	principal := middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: proofOwner, AgentID: proofAgent, TaskID: proofTask}
	wrongAgent := principal
	wrongAgent.AgentID = proofOwner
	wrongOwner := principal
	wrongOwner.UserID = proofAgent
	for _, tc := range []struct {
		name             string
		principal        middleware.Principal
		workspace, optIn string
		status, queries  int
	}{
		{"authenticated task", principal, proofWorkspace, "1", 200, 1},
		{"no opt in", principal, proofWorkspace, "", 200, 0},
		{"personal token", middleware.Principal{CredentialType: middleware.CredentialPAT, UserID: proofOwner}, proofWorkspace, "1", 200, 0},
		{"headers alone", middleware.Principal{}, proofWorkspace, "1", 200, 0},
		{"other workspace", principal, proofOwner, "1", 403, 1},
		{"other agent", wrongAgent, proofWorkspace, "1", 403, 1},
		{"other owner", wrongOwner, proofWorkspace, "1", 403, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &handler.Handler{}
			q := &proofDB{}
			h.Queries = db.New(q)
			req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
			req.Header.Set("X-User-ID", proofOwner)
			req.Header.Set("X-Workspace-ID", tc.workspace)
			req.Header.Set("X-Include-Task-Identity", tc.optIn)
			req.Header.Set("X-Task-ID", proofAgent) // must never replace the principal's task
			req.Header.Set("X-Agent-ID", proofAgent)
			w := httptest.NewRecorder()
			h.GetMe(w, req.WithContext(middleware.WithPrincipal(req.Context(), tc.principal)))
			if w.Code != tc.status || q.queries != tc.queries {
				t.Fatalf("status=%d queries=%d", w.Code, q.queries)
			}
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			proof, ok := body["task_identity"].(map[string]any)
			if tc.status != 200 || tc.queries == 0 {
				if _, sent := body["task_identity"]; sent {
					t.Fatal("unexpected identity disclosure")
				}
				return
			}
			issue, present := proof["issue_id"]
			if body["id"] != proofOwner || !ok || len(proof) != 5 || !present || issue != nil || proof["id"] != proofTask || proof["workspace_id"] != proofWorkspace ||
				proof["agent_id"] != proofAgent || proof["status"] != "running" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected task proof: %v", proof)
			}
		})
	}
}

func TestGetMeTaskIdentityAuth(t *testing.T) {
	const issue = "00000000-0000-4000-8000-000000000005"
	h := &handler.Handler{}
	q := &proofDB{issue: util.MustParseUUID(issue)}
	h.Queries = db.New(q)
	endpoint := middleware.Auth(h.Queries, nil, nil)(http.HandlerFunc(h.GetMe))
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("Authorization", "Bearer mat_test_get_me")
	req.Header.Set("X-Include-Task-Identity", "1")
	req.Header.Set("X-Task-ID", proofOwner)
	req.Header.Set("X-Agent-ID", proofOwner)
	req.Header.Set("X-User-ID", proofAgent)
	w := httptest.NewRecorder()
	endpoint.ServeHTTP(w, req)
	var body struct {
		ID   string            `json:"id"`
		Task map[string]string `json:"task_identity"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || body.ID != proofOwner || body.Task["id"] != proofTask ||
		body.Task["agent_id"] != proofAgent || body.Task["workspace_id"] != proofWorkspace ||
		body.Task["issue_id"] != issue || body.Task["status"] != "running" {
		t.Fatalf("status=%d body=%v", w.Code, body)
	}

	for _, tc := range []struct {
		name, token, workspace string
		status, queries        int
		taskErr                error
	}{
		{"invalid token", "mat_bad", proofWorkspace, http.StatusUnauthorized, 0, nil},
		{"workspace mismatch", "mat_test_get_me", proofOwner, http.StatusForbidden, 0, nil},
		{"missing task", "mat_test_get_me", proofWorkspace, http.StatusForbidden, 1, pgx.ErrNoRows},
		{"query failed", "mat_test_get_me", proofWorkspace, http.StatusInternalServerError, 1, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q.queries, q.taskErr = 0, tc.taskErr
			r := httptest.NewRequest(http.MethodGet, "/api/me", nil)
			r.Header.Set("Authorization", "Bearer "+tc.token)
			r.Header.Set("X-Workspace-ID", tc.workspace)
			r.Header.Set("X-Include-Task-Identity", "1")
			w := httptest.NewRecorder()
			endpoint.ServeHTTP(w, r)
			if w.Code != tc.status || q.queries != tc.queries || strings.Contains(w.Body.String(), "task_identity") {
				t.Fatalf("status=%d queries=%d body=%s", w.Code, q.queries, w.Body.String())
			}
		})
	}
}
