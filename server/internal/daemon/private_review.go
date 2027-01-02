package daemon

import (
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/privatechat"
)

// The authenticated claim vouches for the binding and the input batch.
// Check the wire identities against one another and the local registration
// before touching a provider home. A malformed review must not fall through
// to an ordinary chat run.
func (d *Daemon) validatePrivateReview(task Task, provider string, custom bool) error {
	if !task.PrivateReview && !task.PrivateReviewOnly && !task.PrivateReviewEvidence {
		return nil
	}
	denied := fmt.Errorf("%w: inconsistent private review claim", errInvalidTaskIdentity)
	if !task.PrivateReview || provider != "codex" || task.RuntimeMode != "local" || custom || validateTaskIdentity(task) != nil ||
		task.InitiatorType != "member" || task.InitiatorID != task.RuntimeOwnerID ||
		task.IssueID != "" || task.ProjectID != "" || task.IsProjectMainChat || task.DocID != "" ||
		task.AutopilotRunID != "" || task.WakeupID != "" || task.QuickCreatePrompt != "" ||
		task.ChatIntro || task.ChatChannelType != "" || task.ChatSource != nil || task.ChatFeishuSource != nil ||
		task.ChatType != "" || task.ChatInThread || task.ChatChannelDeliversFiles {
		return denied
	}
	if _, err := taskScopedAuthToken(task); err != nil {
		return denied
	}
	var b privatechat.Binding
	var id pgtype.UUID
	valid := func(dst *pgtype.UUID, value string) bool {
		return dst.Scan(value) == nil && dst.Valid && dst.String() == value && dst.Bytes != [16]byte{}
	}
	if (task.PrivateReviewEvidence && !valid(&id, task.PrivateReviewClaim)) || !valid(&id, task.ID) || !valid(&id, task.RuntimeID) || !valid(&b.Workspace, task.WorkspaceID) ||
		!valid(&b.Owner, task.RuntimeOwnerID) || !valid(&b.Agent, task.AgentID) || b.Session().String() != task.ChatSessionID {
		return denied
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	rt := d.runtimeIndex[task.RuntimeID]
	ws := d.workspaces[task.WorkspaceID]
	if rt.ID != task.RuntimeID || rt.Provider != provider || rt.ProfileID != "" ||
		ws == nil || !slices.Contains(ws.runtimeIDs, task.RuntimeID) {
		return denied
	}
	return nil
}
