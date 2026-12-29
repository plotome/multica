package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"
)

// scanCodexSubagentUsage bills the subagent threads Codex spawned under
// threadID (guardian review, thread_spawn workers and their descendants).
//
// Codex multiplexes those threads on the same app-server connection, but their
// notifications are filtered out of the main thread's state machine, and the
// main thread's thread/tokenUsage/updated covers only the main thread. Each
// subagent writes its own rollout into the task's sessions directory with a
// first session_meta whose source is {"subagent": ...} and whose
// parent_thread_id / session_id name the thread that owns it.
//
// Every token_count in a rollout carries the thread's monotonic
// total_token_usage. Only the growth after startTime is billed: the last total
// at or before startTime is the baseline, and each later snapshot contributes
// its difference from the previous one. A repeated snapshot therefore adds
// nothing, a subagent continued by a later run is billed only for that run's
// growth, and the growth is attributed to the model in effect when it happened.
// The main thread itself is never read here, so it cannot be counted twice.
func scanCodexSubagentUsage(startTime time.Time, codexHome, threadID string) map[string]TokenUsage {
	threadID = strings.TrimSpace(threadID)
	root := codexSessionRoot(codexHome)
	if root == "" || threadID == "" {
		return nil
	}

	type rollout struct {
		path string
		meta codexRolloutMeta
	}
	var subagents []rollout
	parentOf := make(map[string]string)
	sessionOf := make(map[string]string)
	for _, path := range listCodexRollouts(root) {
		meta, ok := readCodexRolloutMeta(path)
		if !ok || !meta.isSubagent() || meta.ID == threadID {
			continue
		}
		subagents = append(subagents, rollout{path: path, meta: meta})
		parentOf[meta.ID] = meta.ParentThreadID
		sessionOf[meta.ID] = meta.SessionID
	}

	// ownedBy follows parent links so a grandchild spawned by a subagent is
	// attributed to the main thread even when only its parent link survives.
	ownedBy := func(id string) bool {
		visited := make(map[string]bool)
		for id != "" && !visited[id] {
			visited[id] = true
			if sessionOf[id] == threadID || parentOf[id] == threadID {
				return true
			}
			id = parentOf[id]
		}
		return false
	}

	var result map[string]TokenUsage
	for _, sub := range subagents {
		if !ownedBy(sub.meta.ID) {
			continue
		}
		// A rollout untouched since the run began cannot hold its usage.
		if info, err := os.Stat(sub.path); err != nil || (!startTime.IsZero() && info.ModTime().Before(startTime)) {
			continue
		}
		for model, raw := range parseCodexSubagentRolloutSince(sub.path, startTime) {
			result = addTokenUsageByModel(result, model, codexTokenUsage(raw))
		}
	}
	return result
}

// parseCodexSubagentRolloutSince returns the per-model growth of a rollout's
// cumulative total_token_usage after startTime. Timestamp-less snapshots are
// treated as baseline until a timestamp after startTime has been seen, the same
// rule the main-thread resume scanner applies.
func parseCodexSubagentRolloutSince(path string, startTime time.Time) map[string]codexRawTokenUsage {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	byModel := make(map[string]codexRawTokenUsage)
	var model string
	var previous codexRawTokenUsage
	previousFound := false
	afterStartBoundary := false

	// A line carrying a large tool result must not hide the records after it,
	// so read like parseCodexSessionFileSince does.
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := readAgentStreamLine(reader)
		if errors.Is(err, bufio.ErrTooLong) {
			continue
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				slog.Warn("codex subagent rollout read failed", "path", path, "error", err)
			}
			break
		}
		if !bytesContainsStr(line, "token_count") && !bytesContainsStr(line, "turn_context") {
			continue
		}
		var evt codexSessionTokenCount
		if err := json.Unmarshal(line, &evt); err != nil || evt.Payload == nil {
			continue
		}
		timestampAfterStart := !startTime.IsZero() && !evt.Timestamp.IsZero() && evt.Timestamp.After(startTime)
		if timestampAfterStart {
			afterStartBoundary = true
		}
		if evt.Type == "turn_context" {
			if evt.Payload.Model != "" {
				model = evt.Payload.Model
			}
			continue
		}
		if evt.Payload.Type != "token_count" || evt.Payload.Info == nil || evt.Payload.Info.TotalTokenUsage == nil {
			// last_token_usage alone cannot be deduplicated against a repeat.
			continue
		}
		snapshotModel := model
		if evt.Payload.Info.Model != "" {
			snapshotModel = evt.Payload.Info.Model
		}
		current := normalizeCodexRawTokenUsage(*evt.Payload.Info.TotalTokenUsage)
		afterStart := startTime.IsZero() || timestampAfterStart || (evt.Timestamp.IsZero() && afterStartBoundary)
		if afterStart {
			delta := current
			if previousFound {
				delta = subtractCodexRawTokenUsage(current, previous)
			}
			if delta != (codexRawTokenUsage{}) {
				if snapshotModel == "" {
					snapshotModel = "unknown"
				}
				byModel[snapshotModel] = addCodexRawTokenUsage(byModel[snapshotModel], delta)
			}
		}
		previous = current
		previousFound = true
	}
	return byModel
}

// addTokenUsageByModel adds u to dst[model], allocating dst when needed. Empty
// usage is not recorded so a subagent with no billable growth leaves no entry.
func addTokenUsageByModel(dst map[string]TokenUsage, model string, u TokenUsage) map[string]TokenUsage {
	if u == (TokenUsage{}) {
		return dst
	}
	if dst == nil {
		dst = make(map[string]TokenUsage)
	}
	cur := dst[model]
	cur.InputTokens += u.InputTokens
	cur.OutputTokens += u.OutputTokens
	cur.CacheReadTokens += u.CacheReadTokens
	cur.CacheWriteTokens += u.CacheWriteTokens
	cur.CostUSDTicks += u.CostUSDTicks
	dst[model] = cur
	return dst
}
