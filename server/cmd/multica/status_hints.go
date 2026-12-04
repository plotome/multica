package main

import (
	"context"
	"fmt"
	"io"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

// statusChangeHint is a fact about a status write the caller may act on. It
// never blocks the write; --output json carries it under "hints".
type statusChangeHint struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// statusReturnsWithoutRun lists the statuses an agent- or squad-assigned issue
// can move back to todo from without the server starting a run: only leaving
// backlog promotes an assigned issue (service.WillEnqueueRun).
// TestStatusHintMatrixMatchesServerTrigger pins this table to that predicate.
var statusReturnsWithoutRun = map[string]bool{
	"done": true, "in_review": true, "blocked": true, "cancelled": true,
}

// statusHints remembers what an issue looked like before a status write, so
// the caller can be told when moving it back to todo starts no run.
type statusHints struct {
	prevStatus string
}

// newStatusHints reads the issue's current status only when the write could
// earn a hint: a move to todo that neither assigns the issue nor suppresses
// runs. A failed read only loses the hint, never the write.
func newStatusHints(ctx context.Context, client *cli.APIClient, issueID string, body map[string]any) statusHints {
	if status, _ := body["status"].(string); status != "todo" {
		return statusHints{}
	}
	for _, field := range []string{"assignee_type", "assignee_id", "suppress_run"} {
		if _, ok := body[field]; ok {
			return statusHints{}
		}
	}
	issue, err := fetchIssue(ctx, client, issueID)
	if err != nil {
		return statusHints{}
	}
	return statusHints{prevStatus: strVal(issue, "status")}
}

// hints returns the hints the write's result earns. A run_outcome means the
// server weighed a run for this write (a workflow handoff, for one), so the
// CLI stays out of it.
func (s statusHints) hints(result map[string]any) []statusChangeHint {
	if !statusReturnsWithoutRun[s.prevStatus] || strVal(result, "status") != "todo" || result["run_outcome"] != nil {
		return nil
	}
	if t := strVal(result, "assignee_type"); t != "agent" && t != "squad" {
		return nil
	}
	key := issueDisplayKey(result)
	return []statusChangeHint{{
		Code:    "status_change_no_run",
		Message: fmt.Sprintf("Moving %s from %s back to todo does not start its assignee's run. To start one, mention the agent in a comment, reassign the issue, or create a wakeup: multica issue wakeup create %s --kind at --after 1m --instruction \"...\"", key, s.prevStatus, key),
	}}
}

// report adds the hints to result for --output json and prints them to w
// otherwise, so stdout stays parseable JSON.
func (s statusHints) report(cmd *cobra.Command, w io.Writer, result map[string]any) {
	hints := s.hints(result)
	if len(hints) == 0 {
		return
	}
	if output, _ := cmd.Flags().GetString("output"); output == "json" {
		result["hints"] = hints
		return
	}
	for _, h := range hints {
		fmt.Fprintln(w, h.Message)
	}
}
