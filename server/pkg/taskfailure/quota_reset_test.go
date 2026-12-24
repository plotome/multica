package taskfailure

import (
	"testing"
	"time"
)

func TestQuotaResetAt(t *testing.T) {
	sgt, err := time.LoadLocation("Asia/Singapore")
	if err != nil {
		t.Skip("time zone database not available")
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04:05", s, sgt)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		name, msg, observed, want string
	}{
		{"claude session", "You've hit your 5-hour limit · resets 10:20am (Asia/Singapore)", "2026-01-24 08:36:15", "2026-01-24 10:21:00"},
		{"claude whole hour, cli noise after", "You've hit your 5-hour limit · resets 12pm (Asia/Singapore); claude stderr: warning", "2026-01-21 11:30:45", "2026-01-21 12:01:00"},
		{"claude past midnight", "You've hit your 5-hour limit · resets 1:50am (Asia/Singapore)", "2026-01-21 22:00:00", "2026-01-22 01:51:00"},
		{"inside the named minute", "You've hit your 5-hour limit · resets 10:20am (Asia/Singapore)", "2026-01-24 10:20:30", "2026-01-24 10:21:00"},
		{"claude weekly", "You've hit your weekly limit · resets Dec 26 at 3am (Asia/Singapore)", "2026-12-23 00:39:45", "2026-12-26 03:01:00"},
		{"claude weekly over new year", "You've hit your weekly limit · resets Jan 2 at 3am (Asia/Singapore)", "2026-12-30 09:00:00", "2027-01-02 03:01:00"},
		{"antigravity", "Individual quota reached. Resets in 4h26m32s.", "2026-01-13 01:25:28", "2026-01-13 05:53:00"},
		{"antigravity seconds only", "Individual quota reached. Resets in 22s.", "2026-01-13 05:51:38", "2026-01-13 05:53:00"},
		{"codex today, local time", "You’ve hit your usage limit. Upgrade or try again at 2:29 PM.", "2026-01-14 11:00:00", "2026-01-14 14:30:00"},
		{"codex dated", "You’ve hit your usage limit. Visit the usage page or try again at Dec 14th, 2026 2:29 PM.", "2026-12-10 23:12:31", "2026-12-14 14:30:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := QuotaResetAt(tc.msg, at(tc.observed))
			if !ok || !got.Equal(at(tc.want)) {
				t.Fatalf("QuotaResetAt = %v, %v; want %s", got, ok, tc.want)
			}
		})
	}

	for _, msg := range []string{
		"You're out of usage credits. Run /usage-credits to keep going.",
		"You've hit your monthly spend limit · raise it in settings",
		"You've hit your 5-hour limit · resets 10:20am (Not/AZone)",
		"Individual quota reached. Resets in 0s.",
		"Individual quota reached. Resets in a while.",
		"",
	} {
		if got, ok := QuotaResetAt(msg, at("2026-01-24 08:36:15")); ok {
			t.Errorf("QuotaResetAt(%q) = %v, want no time", msg, got)
		}
	}
}

func TestQuotaResetFromReport(t *testing.T) {
	now := time.Date(2026, 1, 24, 0, 36, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, msg string
		want      time.Time
	}{
		{"zone named", "You've hit your 5-hour limit \u00b7 resets 10:20am (Asia/Singapore)", time.Date(2026, 1, 24, 2, 21, 0, 0, time.UTC)},
		{"relative", "Individual quota reached. Resets in 1h43m0s.", now.Add(time.Hour + 44*time.Minute)},
		{"daemon's local time", "You've hit your usage limit or try again at 2:29 PM.", time.Time{}},
		{"no time", "You're out of usage credits", time.Time{}},
	} {
		got, ok := QuotaResetFromReport(tc.msg, now)
		if ok == tc.want.IsZero() || !got.Equal(tc.want) {
			t.Errorf("%s: QuotaResetFromReport = %v, %v; want %v", tc.name, got, ok, tc.want)
		}
	}
}
