package agent

import "encoding/json"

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
	if p := c.reviewProof; p != nil && !p.finish(aborted || c.getTurnError() != "") && p.required {
		c.setTurnError("isolated review not confirmed")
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
		if c.pendingReviews[id] || c.reviewProof != nil {
			c.setTurnError("review did not complete")
		}
		delete(c.pendingReviews, id)
	case "interacted":
		// Interaction is not a terminal event.
		if c.reviewProof != nil {
			c.reviewProof.invalid = true
		}
	default:
		if c.reviewProof != nil {
			c.setTurnError("unrecognized reviewer state")
			delete(c.pendingReviews, id)
		}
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
	if c.reviewProof != nil && (kind == "sub_agent_activity" || kind == "collab_agent_spawn_end") {
		c.reviewProof.invalid = true
	}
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

// reviewProof is confined to a single parent turn's notification reader.
// Pair the actual built-in call with the app-server's activity by call ID.
// Keep only in-memory correlation and a bit for each explicit isolation choice.
type reviewProof struct {
	parent                      string
	turn, rpcTurn, version      string
	ended                       bool
	emit                        func(string)
	required, invalid, finished bool
	calls                       map[string]string
	launches                    map[string]string
	children                    map[string]bool
}

func newReviewProof(opts ExecOptions) *reviewProof {
	if !opts.WaitForReviewers || opts.OnReviewStage == nil {
		return nil
	}
	return &reviewProof{emit: opts.OnReviewStage, required: opts.RequireFreshReview, calls: make(map[string]string), launches: make(map[string]string), children: make(map[string]bool)}
}

func (p *reviewProof) observeCall(item map[string]any) {
	if item["type"] != "function_call" {
		return
	}
	name, _ := item["name"].(string)
	if name != "spawn_agent" && name != "collaboration.spawn_agent" {
		return
	}
	if ns := item["namespace"]; ns != nil && ns != "" && (ns != "collaboration" || name != "spawn_agent") {
		p.invalid = true
		return
	}
	call, _ := item["call_id"].(string)
	raw, _ := item["arguments"].(string)
	var args map[string]any
	if call == "" || json.Unmarshal([]byte(raw), &args) != nil {
		p.invalid = true
		return
	}
	_, v1 := args["fork_context"]
	_, v2 := args["fork_turns"]
	var kind string
	switch {
	case !v1 && args["fork_turns"] == "none":
		kind = "v2"
	case !v2 && args["fork_context"] == false:
		kind = "v1"
	default:
		p.invalid = true
		return
	}
	if p.calls[call] != "" {
		p.invalid = true
	}
	p.calls[call] = kind
}

func (p *reviewProof) launch(call, child, version string) {
	_, known := p.children[child]
	if call == "" || child == "" || child == p.parent || known || p.launches[call] != "" {
		p.invalid = true
		return
	}
	if p.version != "" && p.version != version {
		p.invalid = true
	}
	p.version = version
	p.launches[call] = version
	p.children[child] = false
	if len(p.children) == 1 {
		p.emit("started")
	}
}

func (p *reviewProof) observeActivity(item map[string]any) {
	call, _ := item["id"].(string)
	if item["type"] == "subAgentActivity" {
		child, _ := item["agentThreadId"].(string)
		switch item["kind"] {
		case "started":
			p.launch(call, child, "v2")
		case "completed":
			p.complete(child, "v2")
		default:
			p.invalid = true
		}
		return
	}
	if item["senderThreadId"] != p.parent || p.parent == "" {
		p.invalid = true
		return
	}
	switch item["tool"] {
	case "spawnAgent":
		ids, _ := item["receiverThreadIds"].([]any)
		if len(ids) != 1 || item["status"] != "completed" {
			p.invalid = true
			return
		}
		child, _ := ids[0].(string)
		p.launch(call, child, "v1")
	case "wait", "waitAgent":
		if item["status"] != "completed" {
			p.invalid = true
			return
		}
		ids, _ := item["receiverThreadIds"].([]any)
		targets := make(map[string]bool, len(ids))
		for _, value := range ids {
			id, _ := value.(string)
			if _, ok := p.children[id]; !ok || targets[id] {
				p.invalid = true
				return
			}
			targets[id] = true
		}
		states, _ := item["agentsStates"].(map[string]any)
		for child, value := range states {
			if !targets[child] {
				p.invalid = true
				return
			}
			state, _ := value.(map[string]any)
			switch state["status"] {
			case "completed":
				p.complete(child, "v1")
			case "running", "pendingInit", "pending_init":
				if p.children[child] {
					p.invalid = true
				}
			default:
				p.invalid = true
			}
		}
	case "resumeAgent", "sendInput", "followupTask":
		p.invalid = true
	}
}

func (p *reviewProof) complete(child, version string) {
	if p.version != version {
		p.invalid = true
		return
	}
	if _, known := p.children[child]; !known {
		p.invalid = true
		return
	}
	p.children[child] = true
}

func (p *reviewProof) finish(failed bool) bool {
	if p.finished {
		return false
	}
	p.finished = true
	for call, kind := range p.launches {
		if p.calls[call] != kind {
			p.invalid = true
		}
	}
	for _, done := range p.children {
		if !done {
			p.invalid = true
		}
	}
	switch {
	case failed || p.invalid || !p.ended || p.turn == "" || p.rpcTurn != p.turn || len(p.calls) != len(p.launches):
		p.emit("failed")
		return false
	case len(p.children) == 0:
		p.emit("none")
		return false
	default:
		p.emit("returned")
		return true
	}
}
