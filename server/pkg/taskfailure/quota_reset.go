package taskfailure

import (
	"regexp"
	"strings"
	"time"
)

var (
	// Antigravity: "Resets in 70h43m7s."
	quotaResetInRe = regexp.MustCompile(`(?i)\bresets in ((?:\d+h)?(?:\d+m)?(?:\d+s)?)(?:[^0-9a-z]|$)`)
	// Claude Code: "resets 10:20am (Asia/Singapore)" and
	// "resets Dec 26 at 3am (Asia/Singapore)".
	quotaResetAtRe = regexp.MustCompile(`(?i)\bresets (?:([a-z]{3}) (\d{1,2}) at )?(\d{1,2})(?::(\d{2}))? ?([ap]m) \(([\w+/-]+)\)`)
	// Codex: "try again at 2:29 PM" and "try again at Dec 14th, 2026 2:29 PM",
	// in the local time of the machine the CLI runs on.
	quotaTryAgainAtRe = regexp.MustCompile(`(?i)\btry again at (?:([a-z]{3}) (\d{1,2})(?:st|nd|rd|th)?, (\d{4}) )?(\d{1,2}):(\d{2}) ([ap]m)`)
)

// QuotaResetAt reads when an exhausted subscription window reopens from the
// message the agent CLI printed at observedAt. Call it on the machine that ran
// the CLI: observedAt's location stands in for messages that name no time zone.
//
// Messages carry at most minute precision, so the result is the end of the
// minute they name; a run started then is past the reset whichever second of
// that minute it fell on. ok is false when the message names no usable time.
func QuotaResetAt(errMsg string, observedAt time.Time) (reset time.Time, ok bool) {
	if m := quotaResetInRe.FindStringSubmatch(errMsg); m != nil {
		wait, err := time.ParseDuration(strings.ToLower(m[1]))
		if err != nil || wait <= 0 {
			return time.Time{}, false
		}
		return observedAt.Add(wait + time.Minute), true
	}
	if m := quotaResetAtRe.FindStringSubmatch(errMsg); m != nil {
		zone, err := time.LoadLocation(m[6])
		if err != nil {
			return time.Time{}, false
		}
		minute := m[4]
		if minute == "" {
			minute = "00"
		}
		return quotaWallClock(observedAt.In(zone), m[1], m[2], "", m[3]+":"+minute+m[5])
	}
	if m := quotaTryAgainAtRe.FindStringSubmatch(errMsg); m != nil {
		return quotaWallClock(observedAt, m[1], m[2], m[3], m[4]+":"+m[5]+m[6])
	}
	return time.Time{}, false
}

// QuotaResetFromReport is QuotaResetAt for the server, which receives the message
// of a daemon too old to send the reset time itself. It skips messages that mean
// the daemon machine's local time, because the server does not know its zone.
func QuotaResetFromReport(errMsg string, receivedAt time.Time) (reset time.Time, ok bool) {
	if !quotaResetInRe.MatchString(errMsg) && !quotaResetAtRe.MatchString(errMsg) {
		return time.Time{}, false
	}
	return QuotaResetAt(errMsg, receivedAt)
}

// quotaWallClock resolves a reset the CLI wrote as wall-clock text to the first
// matching minute that has not ended at now, in now's location.
func quotaWallClock(now time.Time, month, day, year, clock string) (time.Time, bool) {
	at, err := time.Parse("3:04PM", strings.ToUpper(clock))
	if err != nil {
		return time.Time{}, false
	}
	endOfMinute := func(y int, mo time.Month, d int) time.Time {
		return time.Date(y, mo, d, at.Hour(), at.Minute()+1, 0, 0, now.Location())
	}
	if month == "" {
		reset := endOfMinute(now.Year(), now.Month(), now.Day())
		if reset.Before(now) {
			reset = endOfMinute(now.Year(), now.Month(), now.Day()+1)
		}
		return reset, true
	}
	date, err := time.Parse("Jan 2", month+" "+day)
	if err != nil {
		return time.Time{}, false
	}
	if year != "" {
		y, err := time.Parse("2006", year)
		if err != nil {
			return time.Time{}, false
		}
		return endOfMinute(y.Year(), date.Month(), date.Day()), true
	}
	reset := endOfMinute(now.Year(), date.Month(), date.Day())
	if reset.Before(now) {
		reset = endOfMinute(now.Year()+1, date.Month(), date.Day())
	}
	return reset, true
}
