package taskidentitytest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const selfPAT = "mul_synthetic_self_only"
const proofToken = "00000000-0000-4000-8000-000000000006"

type patSelfDB struct {
	proofDB
	reads          int
	scopes         []string
	bound, changed string
}

// Auth asynchronously records last use on cache misses.
func (*patSelfDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (q *patSelfDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.HasPrefix(sql, "-- name: GetPersonalAccessTokenByHash ") && args[0] == auth.HashToken(selfPAT):
		q.reads++
		if q.reads > 1 && q.changed == "revoked" {
			return failedRow{pgx.ErrNoRows}
		}
		if q.reads > 1 && q.changed == "error" {
			return failedRow{errors.New(selfPAT)}
		}
		return proofScan(func(out ...any) {
			*out[0].(*pgtype.UUID) = util.MustParseUUID(proofToken)
			*out[1].(*pgtype.UUID) = util.MustParseUUID(proofOwner)
			*out[2].(*string) = selfPAT
			*out[9].(*[]string) = q.scopes
			if q.bound != "" {
				*out[10].(*pgtype.UUID) = util.MustParseUUID(q.bound)
			}
			if q.reads > 1 {
				switch q.changed {
				case "token":
					*out[0].(*pgtype.UUID) = util.MustParseUUID(proofAgent)
				case "user":
					*out[1].(*pgtype.UUID) = util.MustParseUUID(proofAgent)
				case "workspace":
					*out[10].(*pgtype.UUID) = util.MustParseUUID(proofAgent)
				case "scope":
					*out[9].(*[]string) = []string{auth.PATScopeMCPRead}
				}
			}
		})
	case strings.HasPrefix(sql, "-- name: GetMemberByUserAndWorkspace ") && args[0] == util.MustParseUUID(proofOwner) && args[1] == util.MustParseUUID(proofWorkspace):
		return proofScan(func(out ...any) {
			*out[1].(*pgtype.UUID) = util.MustParseUUID(proofWorkspace)
			*out[2].(*pgtype.UUID) = util.MustParseUUID(proofOwner)
			*out[3].(*string) = "member"
		})
	}
	return q.proofDB.QueryRow(ctx, sql, args...)
}

func TestPATSelfAuth(t *testing.T) {
	for _, tc := range []struct {
		name, token, workspace string
		status                 int
	}{
		{"self", selfPAT, proofWorkspace, 200},
		{"bound", selfPAT, proofWorkspace, 200},
		{"missing", "", proofWorkspace, 403},
		{"unknown", "mul_unknown", proofWorkspace, 401},
		{"task", "mat_test_get_me", proofWorkspace, 403},
		{"cookie", selfPAT, proofWorkspace, 403},
		{"mcp", selfPAT, proofWorkspace, 403},
		{"wrong binding", selfPAT, proofWorkspace, 403},
		{"nonmember", selfPAT, proofAgent, 404},
		{"no workspace", selfPAT, "", 400},
		{"query", selfPAT, proofWorkspace, 403},
		{"body", selfPAT, proofWorkspace, 403},
		{"revoked", selfPAT, proofWorkspace, 403},
		{"token", selfPAT, proofWorkspace, 403},
		{"user", selfPAT, proofWorkspace, 403},
		{"workspace", selfPAT, proofWorkspace, 403},
		{"scope", selfPAT, proofWorkspace, 403},
		{"error", selfPAT, proofWorkspace, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &patSelfDB{changed: tc.name}
			req := httptest.NewRequest("GET", "/api/me/pat", nil)
			req.Header.Set("X-Workspace-ID", tc.workspace)
			req.Header.Set("X-User-ID", proofAgent)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			switch tc.name {
			case "bound":
				q.bound = proofWorkspace
			case "wrong binding":
				q.bound = proofAgent
			case "cookie":
				req.Header.Del("Authorization")
				req.AddCookie(&http.Cookie{Name: "multica_auth", Value: selfPAT})
			case "mcp":
				q.scopes = []string{auth.PATScopeMCPRead}
			case "query":
				req.URL.RawQuery = "token_id=" + proofAgent
			case "body":
				req.ContentLength = 1
			}
			h := &handler.Handler{Queries: db.New(q)}
			endpoint := handler.RequirePATBearer(middleware.Auth(h.Queries, nil, nil)(middleware.RequireWorkspaceMember(h.Queries)(http.HandlerFunc(h.CurrentPersonalAccessToken))))
			w := httptest.NewRecorder()
			endpoint.ServeHTTP(w, req)
			if w.Code != tc.status || len(w.Header().Values("Set-Cookie")) != 0 || strings.Contains(w.Body.String(), selfPAT) {
				t.Fatalf("unsafe or unexpected response, status %d, want %d", w.Code, tc.status)
			}
			if tc.status != 200 {
				for _, id := range []string{proofToken, proofOwner, proofWorkspace} {
					if strings.Contains(w.Body.String(), id) {
						t.Fatal("error disclosed identity")
					}
				}
				return
			}
			want := map[string]string{"token_id": proofToken, "user_id": proofOwner, "workspace_id": proofWorkspace}
			var got map[string]string
			if q.reads != 2 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
				t.Fatal("missing revalidation or invalid PAT response")
			}
		})
	}
}
