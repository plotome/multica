package agent

// Never use another thread's messages as output. Only the current parent's
// tool notifications (after the thread and resume gates) can settle a reviewer.
// The normal cancellation, process-exit and inactivity paths still apply.
func (c *codexClient) finishAfterReviews(aborted bool) {
	if c.waitForReviewers && !aborted && len(c.reviewCalls) > 0 {
		c.setTurnError("incomplete reviewer operation")
	}
	if c.waitForReviewers && !aborted && len(c.pendingReviews) > 0 {
		c.reviewParentDone = true
		return
	}
	if c.onTurnDone != nil {
		c.onTurnDone(aborted)
	}
}

func (c *codexClient) reviewStatus(id, status string) {
	if id == "" {
		c.setTurnError("missing reviewer identity")
		return
	}
	switch status {
	case "started", "pendingInit", "running", "pending_init":
		if c.pendingReviews == nil {
			c.pendingReviews = make(map[string]bool)
		}
		c.pendingReviews[id] = true
	case "completed":
		delete(c.pendingReviews, id)
	case "interrupted", "errored", "shutdown", "notFound", "not_found", "failed":
		if c.pendingReviews[id] {
			c.setTurnError("review did not complete")
		}
		delete(c.pendingReviews, id)
	}
}

func (c *codexClient) releaseReviews() {
	if c.reviewParentDone && len(c.pendingReviews) == 0 {
		c.reviewParentDone = false
		// The parent ended before it could incorporate every result. Drain, but
		// never report the premature answer as a successful review.
		c.setTurnError("parent ended before collecting all reviews")
		c.finishAfterReviews(false)
	}
}

func (c *codexClient) reviewCallStarted(id string) {
	if c.reviewCalls == nil {
		c.reviewCalls = make(map[string]bool)
	}
	c.reviewCalls[id] = true
}

// An old wait can be replayed after a follow-up restarts the same thread.
func (c *codexClient) reviewCallFinished(id string) {
	delete(c.reviewCalls, id)
	if id != "" {
		if c.reviewReceipts == nil {
			c.reviewReceipts = make(map[string]bool)
		}
		c.reviewReceipts[id] = true
	}
}

func (c *codexClient) observeReview(item map[string]any) {
	defer c.releaseReviews()
	if item["type"] == "subAgentActivity" {
		id, _ := item["agentThreadId"].(string)
		kind, _ := item["kind"].(string)
		c.reviewStatus(id, kind)
		return
	}
	ids, _ := item["receiverThreadIds"].([]any)
	switch item["tool"] {
	case "spawnAgent", "resumeAgent", "sendInput", "followupTask":
		if item["status"] != "completed" || len(ids) == 0 {
			c.setTurnError("review launch was not confirmed")
		}
		for _, value := range ids {
			id, _ := value.(string)
			c.reviewStatus(id, "started")
		}
		// A launch snapshot may describe the previous turn on a reused
		// thread. Only a subsequent result can settle the new request.
		return
	}
	states, _ := item["agentsStates"].(map[string]any)
	for id, state := range states {
		entry, _ := state.(map[string]any)
		status, _ := entry["status"].(string)
		c.reviewStatus(id, status)
	}
}

func (c *codexClient) observeLegacyReview(kind string, msg map[string]any) {
	defer c.releaseReviews()
	if turn, _ := msg["turn_id"].(string); turn != "" && c.legacyTurnID != "" && turn != c.legacyTurnID {
		return
	}
	call, _ := msg["call_id"].(string)
	if kind == "sub_agent_activity" {
		call, _ = msg["event_id"].(string)
	}
	if c.reviewReceipts[call] {
		return
	}
	switch kind {
	case "collab_agent_spawn_begin", "collab_agent_interaction_begin", "collab_resume_begin":
		c.reviewCallStarted(call)
	case "sub_agent_activity":
		c.reviewCallFinished(call)
		id, _ := msg["agent_thread_id"].(string)
		activity, _ := msg["kind"].(string)
		c.reviewStatus(id, activity)
	case "collab_agent_spawn_end", "collab_agent_interaction_end", "collab_resume_end":
		c.reviewCallFinished(call)
		id, _ := msg["new_thread_id"].(string)
		if id == "" {
			id, _ = msg["receiver_thread_id"].(string)
		}
		c.reviewStatus(id, "started")
	case "collab_waiting_end":
		c.reviewCallFinished(call)
		states, _ := msg["statuses"].(map[string]any)
		for id, state := range states {
			if status, ok := state.(string); ok {
				c.reviewStatus(id, status)
			}
			if statuses, ok := state.(map[string]any); ok {
				for status := range statuses {
					c.reviewStatus(id, status)
				}
			}
		}
	}
}
