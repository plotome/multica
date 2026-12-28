package main

import (
	"slices"
	"testing"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// In a workspace whose agents all belong to one member, agents working an issue
// among themselves must not fill that member's inbox. A reply in the member's
// own thread still reaches them, and so does everything on an issue they filed
// or follow by hand, or with others_issues=all.
func TestAgentWorkStaysOutOfTheInbox(t *testing.T) {
	queries := db.New(testPool)
	bus := newNotificationBus(t, queries)

	member := func(email string) string {
		id := createNotificationMember(t, email)
		t.Cleanup(func() { cleanupTestUser(t, email) })
		return id
	}
	owner := member("agent-work-owner@multica.ai")
	delegate := member("agent-work-delegate@multica.ai")
	commenter := member("agent-work-commenter@multica.ai")
	follower := member("agent-work-follower@multica.ai")
	optedIn := member("agent-work-opted-in@multica.ai")
	setOthersIssuesPref(t, commenter, "key_updates")
	setOthersIssuesPref(t, optedIn, "all")

	f := workspaceFixture(t)
	runtimeID := f.Runtime(t, "agent-work-runtime", testutil.Cols{"owner_id": owner})
	agentID := f.Agent(t, "agent-work-agent", runtimeID, testutil.Cols{"owner_id": owner})
	issueID := f.Issue(t, "agent work issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   agentID,
	})
	t.Cleanup(func() { cleanupInboxForIssue(t, issueID) })
	addTestSubscriber(t, issueID, "member", owner, "commenter")
	addTestSubscriber(t, issueID, "member", delegate, "delegated")
	addTestSubscriber(t, issueID, "member", commenter, "commenter")
	addTestSubscriber(t, issueID, "member", follower, "manual")
	addTestSubscriber(t, issueID, "member", optedIn, "delegated")

	filedID := f.Issue(t, "agent work issue the owner filed", testutil.Cols{
		"creator_id":    owner,
		"assignee_type": "agent",
		"assignee_id":   agentID,
	})
	t.Cleanup(func() { cleanupInboxForIssue(t, filedID) })
	addTestSubscriber(t, filedID, "member", owner, "creator")

	rootID := f.Comment(t, issueID, "a question from the owner", testutil.Cols{"author_id": owner})
	agentComment := func(onIssue, content string, parentID *string) {
		commentID := f.Comment(t, onIssue, content, testutil.Cols{
			"author_type": "agent", "author_id": agentID, "parent_id": parentID,
		})
		bus.Publish(events.Event{
			Type:        protocol.EventCommentCreated,
			WorkspaceID: testWorkspaceID,
			ActorType:   "agent",
			ActorID:     agentID,
			Payload: map[string]any{
				"comment": handler.CommentResponse{
					ID:         commentID,
					IssueID:    onIssue,
					AuthorType: "agent",
					AuthorID:   agentID,
					Content:    content,
					Type:       "comment",
					ParentID:   parentID,
				},
				"issue_title":  "agent work issue",
				"issue_status": "in_progress",
			},
		})
	}
	check := func(when, name, userID string, want ...string) {
		t.Helper()
		if got := inboxTypes(t, queries, userID); !slices.Equal(got, want) {
			t.Errorf("%s, %s: inbox %v, want %v", when, name, got, want)
		}
	}

	agentComment(issueID, "batch 12 is ready for review", nil)
	check("agent chatter", "own agent's commenter", owner)
	check("agent chatter", "delegated", delegate)
	check("agent chatter", "other commenter", commenter)
	check("agent chatter", "follows by hand", follower, "new_comment")
	check("agent chatter", "others_issues=all", optedIn, "new_comment")

	agentComment(issueID, "the answer to your question", &rootID)
	check("reply in the owner's thread", "own agent's commenter", owner, "new_comment")
	check("reply in the owner's thread", "delegated", delegate)

	agentComment(filedID, "done, please take a look", nil)
	check("chatter on an issue the owner filed", "filed it", owner, "new_comment", "new_comment")
}
