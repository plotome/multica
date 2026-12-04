package daemon

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// pruneCodexConversations retires whole Codex conversation homes with the same
// lifecycle as persistent local worktrees: the owning issue is done, cancelled
// or gone, the chat is archived or deleted, or (for docs, which have no
// terminal state) nothing more than idleness — and in every case the
// conversation has been idle past the Codex session retention. A conversation
// that never bound a session is reclaimed on idleness alone, since nothing can
// resume from it. Removal happens in execenv under the conversation lock.
func (d *Daemon) pruneCodexConversations(ctx context.Context, verify execenv.CodexArchiveVerifier, stats *gcStats) {
	retention := d.cfg.GCCodexSessionTTL
	if retention <= 0 {
		return
	}
	if n, bytes := execenv.RemoveDetachedCodexConversations(d.cfg.Profile, d.logger); n > 0 {
		stats.bytesReclaimed += bytes
		stats.codexHomeBytesReclaimed += bytes
	}
	convs, err := execenv.ListCodexConversations(d.cfg.Profile)
	if err != nil {
		d.logger.Warn("gc: list Codex conversations failed", "error", err)
		return
	}
	if len(convs) == 0 {
		return
	}

	workspaceIDs := d.watchedWorkspaceIDs()
	if d.codexIdentityUnrecoverable == nil {
		d.codexIdentityUnrecoverable = map[string]struct{}{}
	}
	issuesByWorkspace := map[string][]string{}
	for i := range convs {
		if ctx.Err() != nil {
			return
		}
		c := &convs[i]
		if c.Identity == nil {
			if _, known := d.codexIdentityUnrecoverable[c.Root]; !known {
				id, err := execenv.RecoverCodexConversationIdentity(c.Root, workspaceIDs)
				if err != nil {
					d.logger.Warn("gc: recover Codex conversation identity failed", "root", c.Root, "error", err)
				}
				if id == nil {
					d.codexIdentityUnrecoverable[c.Root] = struct{}{}
				} else {
					c.Identity = id
					stats.codexConversationIdentitiesRecovered++
				}
			}
		}
		if c.Identity != nil && c.Identity.Kind == string(execenv.GCKindIssue) {
			issuesByWorkspace[c.Identity.WorkspaceID] = append(issuesByWorkspace[c.Identity.WorkspaceID], c.Identity.ID)
		}
	}

	issueRetired := d.retiredIssues(ctx, issuesByWorkspace)
	chatRetired := map[string]bool{}
	type candidate struct {
		conv    execenv.CodexConversation
		retired *execenv.CodexConversationIdentity
		size    int64
	}
	plan := make([]candidate, 0, len(convs))
	for _, c := range convs {
		var retired *execenv.CodexConversationIdentity
		if c.Identity != nil {
			switch c.Identity.Kind {
			case string(execenv.GCKindIssue):
				if issueRetired[c.Identity.ID] {
					retired = c.Identity
				}
			case string(execenv.GCKindChat):
				done, seen := chatRetired[c.Identity.ID]
				if !seen && d.client != nil {
					status, err := d.client.GetChatSessionGCCheck(ctx, c.Identity.ID)
					done = (err != nil && isAccessNotFound(err)) || (err == nil && status.Status == "archived")
					chatRetired[c.Identity.ID] = done
				}
				if done {
					retired = c.Identity
				}
			case string(execenv.GCKindDoc):
				retired = c.Identity
			}
		}
		next := candidate{conv: c, retired: retired}
		if retired != nil {
			next.size = dirSize(c.Root)
		}
		plan = append(plan, next)
	}
	// Archive verification can take a minute per conversation; free the most
	// space first. Retired conversations come before the never-bound ones.
	sort.SliceStable(plan, func(i, j int) bool {
		if (plan[i].retired != nil) != (plan[j].retired != nil) {
			return plan[i].retired != nil
		}
		return plan[i].size > plan[j].size
	})

	now := time.Now()
	for _, p := range plan {
		if ctx.Err() != nil {
			return
		}
		c := p.conv
		reclaimed, bytes, err := execenv.ReclaimCodexConversation(ctx, c.Root, p.retired, retention, now, verify)
		if errors.Is(err, execenv.ErrCodexArchiveUnverified) {
			stats.codexConversationsUnverified++
			d.logger.Debug("gc: keep unarchived Codex conversation", "root", c.Root, "error", err)
		} else if err != nil {
			d.logger.Warn("gc: reclaim Codex conversation failed", "root", c.Root, "error", err)
		}
		if reclaimed {
			delete(d.codexIdentityUnrecoverable, c.Root)
			stats.codexHomesReclaimed++
			stats.codexHomeBytesReclaimed += bytes
			stats.bytesReclaimed += bytes
		} else if c.Identity == nil {
			stats.codexConversationsUnidentified++
		}
	}
}

// retiredIssues reports the issues whose Codex conversations may be retired:
// done, cancelled, or no longer visible to this daemon. A failed batch leaves
// its issues out, which keeps their conversations.
func (d *Daemon) retiredIssues(ctx context.Context, issuesByWorkspace map[string][]string) map[string]bool {
	retired := map[string]bool{}
	if d.client == nil {
		return retired
	}
	for workspaceID, ids := range issuesByWorkspace {
		sort.Strings(ids)
		ids = compactStrings(ids)
		for start := 0; start < len(ids); start += issueGCBatchSize {
			if ctx.Err() != nil {
				return retired
			}
			end := min(start+issueGCBatchSize, len(ids))
			results, err := d.client.GetIssueGCChecks(ctx, workspaceID, ids[start:end])
			if err != nil {
				d.logger.Warn("gc: Codex conversation issue check failed", "workspace", workspaceID, "count", end-start, "error", err)
				continue
			}
			for id, result := range results {
				if result.Err != nil {
					continue
				}
				retired[id] = !result.Found || result.Status == "done" || result.Status == "cancelled"
			}
		}
	}
	return retired
}

func compactStrings(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

func (d *Daemon) watchedWorkspaceIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	ids := make([]string, 0, len(d.workspaces))
	for id := range d.workspaces {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
