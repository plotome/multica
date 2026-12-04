package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/spf13/cobra"
)

// Moving an agent issue back to todo starts no run, and the CLI says so: a
// line on stderr in text mode, a "hints" entry in --output json. The write is
// never blocked, and writes that may start a run stay quiet.
func TestIssueStatusTodoHints(t *testing.T) {
	queued := map[string]any{"target_type": "agent", "target_id": "agent-1", "status": "queued", "reason_code": "queued"}
	for _, tc := range []struct {
		name         string
		cmd          string
		output       string
		prevStatus   string
		assigneeType string
		noStart      bool
		runOutcome   any
		wantHint     bool
	}{
		{name: "blocked to todo, agent", cmd: "status", output: "table", prevStatus: "blocked", assigneeType: "agent", wantHint: true},
		{name: "blocked to todo, agent, json", cmd: "status", output: "json", prevStatus: "blocked", assigneeType: "agent", wantHint: true},
		{name: "done to todo, squad", cmd: "status", output: "table", prevStatus: "done", assigneeType: "squad", wantHint: true},
		{name: "update --status todo from in_review", cmd: "update", output: "table", prevStatus: "in_review", assigneeType: "agent", wantHint: true},
		{name: "update --status todo from cancelled, json", cmd: "update", output: "json", prevStatus: "cancelled", assigneeType: "agent", wantHint: true},
		{name: "backlog to todo", cmd: "status", output: "json", prevStatus: "backlog", assigneeType: "agent", runOutcome: queued},
		{name: "member assignee", cmd: "status", output: "json", prevStatus: "blocked", assigneeType: "member"},
		{name: "member assignee, text", cmd: "status", output: "table", prevStatus: "blocked", assigneeType: "member"},
		{name: "in_progress to todo", cmd: "status", output: "table", prevStatus: "in_progress", assigneeType: "agent"},
		{name: "--no-start", cmd: "status", output: "json", prevStatus: "blocked", assigneeType: "agent", noStart: true},
		{name: "server weighed a run (workflow handoff)", cmd: "status", output: "json", prevStatus: "blocked", assigneeType: "agent", runOutcome: queued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				issue := map[string]any{"id": "issue-1", "identifier": "MUL-1", "status": tc.prevStatus, "assignee_type": tc.assigneeType, "assignee_id": "assignee-1"}
				switch {
				case r.Method == http.MethodGet && (r.URL.Path == "/api/issues/MUL-1" || r.URL.Path == "/api/issues/issue-1"):
					_ = json.NewEncoder(w).Encode(issue)
				case r.Method == http.MethodPut && r.URL.Path == "/api/issues/issue-1":
					issue["status"] = "todo"
					if tc.runOutcome != nil {
						issue["run_outcome"] = tc.runOutcome
					}
					_ = json.NewEncoder(w).Encode(issue)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			setCLITestServerEnv(t, srv.URL)
			t.Setenv("MULTICA_TASK_CONFIG_ROOT", t.TempDir())
			t.Setenv("MULTICA_TOKEN", "mat_test-token")

			var cmd *cobra.Command
			run, args := runIssueStatus, []string{"MUL-1", "todo"}
			if tc.cmd == "update" {
				cmd = newIssueUpdateTestCmd()
				_ = cmd.Flags().Set("status", "todo")
				run, args = runIssueUpdate, []string{"MUL-1"}
			} else {
				cmd = newIssueStatusTestCmd()
			}
			_ = cmd.Flags().Set("output", tc.output)
			if tc.noStart {
				_ = cmd.Flags().Set("no-start", "true")
			}

			stderr := captureStderr(t)
			stdout, err := captureStdout(t, func() error { return run(cmd, args) })
			errOut := stderr.read()
			stderr.restore()
			if err != nil {
				t.Fatalf("%s: %v", tc.cmd, err)
			}

			const hint = "back to todo does not start its assignee's run"
			const wakeup = "multica issue wakeup create MUL-1 --kind at --after 1m"
			if tc.output != "json" {
				if got := strings.Contains(errOut, hint) && strings.Contains(errOut, wakeup); got != tc.wantHint {
					t.Fatalf("stderr = %q, want hint %v", errOut, tc.wantHint)
				}
				return
			}
			if strings.Contains(errOut, hint) {
				t.Fatalf("json mode printed the hint as text: %q", errOut)
			}
			var result map[string]any
			if err := json.Unmarshal([]byte(stdout), &result); err != nil {
				t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
			}
			hints, _ := result["hints"].([]any)
			if !tc.wantHint {
				if result["hints"] != nil {
					t.Fatalf("hints = %v, want none", result["hints"])
				}
				return
			}
			if len(hints) != 1 {
				t.Fatalf("hints = %v, want one", result["hints"])
			}
			h, _ := hints[0].(map[string]any)
			msg, _ := h["message"].(string)
			if h["code"] != "status_change_no_run" || !strings.Contains(msg, hint) || !strings.Contains(msg, wakeup) {
				t.Fatalf("hint = %v", h)
			}
		})
	}
}

// The CLI keeps its own copy of when a move to todo starts no run. This pins
// it to the server's predicate: if WillEnqueueRun starts treating another
// status change as a trigger, this fails and statusReturnsWithoutRun must
// follow.
func TestStatusHintMatrixMatchesServerTrigger(t *testing.T) {
	builtIn := []string{"backlog", "todo", "in_progress", "in_review", "done", "blocked", "cancelled"}
	for _, assigneeType := range []string{"agent", "squad", "member"} {
		for _, prev := range builtIn {
			if prev == "todo" {
				continue
			}
			trigger := serverConsidersRun(t, prev, assigneeType)
			wantTrigger := prev == "backlog" && assigneeType != "member"
			if trigger != wantTrigger {
				t.Errorf("server: %s issue %s -> todo considers a run = %v, want %v; update statusReturnsWithoutRun", assigneeType, prev, trigger, wantTrigger)
			}
			hints := statusHints{prevStatus: prev}.hints(map[string]any{"identifier": "MUL-1", "status": "todo", "assignee_type": assigneeType})
			wantHint := statusReturnsWithoutRun[prev] && assigneeType != "member"
			if (len(hints) > 0) != wantHint {
				t.Errorf("cli: %s issue %s -> todo hint = %v, want %v", assigneeType, prev, len(hints) > 0, wantHint)
			}
			if len(hints) > 0 && trigger {
				t.Errorf("cli hints for %s issue %s -> todo, which the server may run", assigneeType, prev)
			}
		}
	}
}

// serverConsidersRun asks service.WillEnqueueRun whether a status-only move to
// todo is a run trigger. A write that is no trigger returns before reading the
// database, so the probe's queries mark a trigger even though they fail.
func serverConsidersRun(t *testing.T, prev, assigneeType string) bool {
	t.Helper()
	probe := &queryProbe{}
	svc := &service.IssueService{Queries: db.New(probe)}
	issue := db.Issue{
		Status:       "todo",
		WorkspaceID:  pgtype.UUID{Bytes: [16]byte{1}, Valid: true},
		ID:           pgtype.UUID{Bytes: [16]byte{2}, Valid: true},
		AssigneeType: pgtype.Text{String: assigneeType, Valid: true},
		AssigneeID:   pgtype.UUID{Bytes: [16]byte{3}, Valid: true},
	}
	trigger, run := svc.WillEnqueueRun(context.Background(), service.IssueTriggerInput{Issue: issue, PrevStatus: prev, StatusChanged: true}, service.IssueTriggerProbe{})
	return run || trigger.DeclineReason != "" || probe.queried
}

var errProbeQuery = errors.New("query probe")

type queryProbe struct{ queried bool }

func (p *queryProbe) Exec(context.Context, string, ...interface{}) (pgconn.CommandTag, error) {
	p.queried = true
	return pgconn.CommandTag{}, errProbeQuery
}

func (p *queryProbe) Query(context.Context, string, ...interface{}) (pgx.Rows, error) {
	p.queried = true
	return nil, errProbeQuery
}

func (p *queryProbe) QueryRow(context.Context, string, ...interface{}) pgx.Row {
	p.queried = true
	return probeRow{}
}

type probeRow struct{}

func (probeRow) Scan(...any) error { return errProbeQuery }
