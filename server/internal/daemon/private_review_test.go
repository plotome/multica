package daemon

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/privatechat"
)

func TestPrivateReviewClaim(t *testing.T) {
	id := func() pgtype.UUID { return pgtype.UUID{Bytes: uuid.New(), Valid: true} }
	b := privatechat.Binding{Agent: id(), Workspace: id(), Owner: id()}
	rt := Runtime{ID: uuid.NewString(), Provider: "codex"}
	task := Task{
		PrivateReview: true, ID: uuid.NewString(), WorkspaceID: b.Workspace.String(),
		AgentID: b.Agent.String(), Agent: &AgentData{ID: b.Agent.String()},
		ChatSessionID: b.Session().String(), RuntimeID: rt.ID, RuntimeMode: "local",
		RuntimeOwnerID: b.Owner.String(), InitiatorType: "member", InitiatorID: b.Owner.String(), AuthToken: "mat_synthetic",
	}
	d := Daemon{
		workspaces:   map[string]*workspaceState{task.WorkspaceID: {runtimeIDs: []string{rt.ID}}},
		runtimeIndex: map[string]Runtime{rt.ID: rt},
	}
	if err := d.validatePrivateReview(task, "codex", false); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Task){
		"no evidence grant":      func(c *Task) { c.PrivateReview = false; c.PrivateReviewEvidence = true },
		"no live delivery":       func(c *Task) { c.PrivateReviewEvidence = true },
		"untrusted continuation": func(c *Task) { c.PrivateReview = false; c.PrivateReviewOnly = true },
		"wrong session":          func(c *Task) { c.ChatSessionID = uuid.NewString() },
		"wrong workspace":        func(c *Task) { c.WorkspaceID = uuid.NewString() },
		"wrong owner":            func(c *Task) { c.RuntimeOwnerID = uuid.NewString() },
		"wrong runtime":          func(c *Task) { c.RuntimeID = uuid.NewString() },
		"wrong agent":            func(c *Task) { c.AgentID = uuid.NewString() },
		"issue":                  func(c *Task) { c.IssueID = uuid.NewString() },
		"channel":                func(c *Task) { c.ChatChannelType = "slack" },
		"no token":               func(c *Task) { c.AuthToken = "" },
		"non-local":              func(c *Task) { c.RuntimeMode = "cloud" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := task
			change(&bad)
			if d.validatePrivateReview(bad, "codex", false) == nil {
				t.Fatal("claim accepted")
			}
		})
	}
	if d.validatePrivateReview(task, "codex", true) == nil || d.validatePrivateReview(task, "claude", false) == nil {
		t.Fatal("unexpected runtime accepted")
	}
	rt.ProfileID = uuid.NewString()
	d.runtimeIndex[rt.ID] = rt
	if d.validatePrivateReview(task, "codex", false) == nil {
		t.Fatal("custom profile accepted")
	}
	task.PrivateReview = false
	task.ChatMessage = "private_review: true"
	if err := d.validatePrivateReview(task, "codex", true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buildChatPrompt(task), "Wait for every reviewer") {
		t.Fatal("ordinary chat was modified")
	}
	task.PrivateReview = true
	task.PrivateReviewOnly = true
	for _, prior := range []string{"", uuid.NewString()} {
		task.PriorSessionID = prior
		prompt := buildChatPrompt(task)
		if !strings.Contains(prompt, "Wait for every reviewer") || !strings.Contains(prompt, "MULTICA_PRIVATE_SILENT") || strings.Contains(prompt, "attachment upload") {
			t.Fatal("inconsistent review instructions")
		}
	}
}
