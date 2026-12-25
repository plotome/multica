package service

import (
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestQuotaRetryAt(t *testing.T) {
	const quota = "agent_error.provider_quota_limit"
	now := time.Date(2026, 1, 24, 8, 36, 0, 0, time.UTC)
	after := func(d time.Duration) *time.Time { at := now.Add(d); return &at }
	for _, tc := range []struct {
		name   string
		reason string
		resets *time.Time
		want   bool
	}{
		{"within the session window", quota, after(104 * time.Minute), true},
		{"a full session window", quota, after(5*time.Hour + time.Minute), true},
		{"already reset when a late report arrives", quota, after(-time.Minute), true},
		{"longer than a session window", quota, after(5*time.Hour + 2*time.Minute), false},
		{"weekly", quota, after(70 * time.Hour), false},
		{"no reset time", quota, nil, false},
		{"another reason", "agent_error.provider_auth_or_access", after(time.Hour), false},
	} {
		at, ok := quotaRetryAt(tc.reason, tc.resets, now)
		if ok != tc.want || ok && !at.Equal(*tc.resets) {
			t.Errorf("%s: quotaRetryAt = %v, %v; want ok %v", tc.name, at, ok, tc.want)
		}
	}
}

// A sub-issue that waits for its usage limit to reset is still being worked on:
// a parent that waits for delivery hears about it once, when the continued run
// ends, not when the limit stopped the first one.
func TestQuotaWaitIsNotADelivery(t *testing.T) {
	c := newDeliveryWave(t)
	child, run := c.worker(t, 0)
	c.Exec(t, "UPDATE agent_task_queue SET max_attempts=2 WHERE id=$1", run)

	resetsAt := time.Now().Add(2 * time.Hour)
	failed, _, err := c.s.Tasks.FailTaskWithTransition(t.Context(), parseTestUUID(t, run), protocol.TaskFailRequest{
		Error: "You've hit your 5-hour limit", FailureReason: "agent_error.provider_quota_limit", QuotaResetsAt: &resetsAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.s.Tasks.NotifyTaskFinished(*failed)
	retry := c.text(t, "SELECT id::text FROM agent_task_queue WHERE retry_of_task_id=$1 AND status='deferred'", run)
	c.woken(t, "waiting for the limit to reset", 0)

	c.Exec(t, "UPDATE agent_task_queue SET status='running',started_at=now() WHERE id=$1", retry)
	c.byRun(t, retry, "UPDATE issue SET status='in_review' WHERE id=$1", child)
	c.end(t, retry, "completed")
	c.woken(t, "after the continued run delivered", 1)
	wantOutcomes(t, "after the continued run delivered", c.outcomes(t), map[string]string{child: "delivered*"})
}
