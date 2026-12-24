package service

import (
	"testing"
	"time"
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
