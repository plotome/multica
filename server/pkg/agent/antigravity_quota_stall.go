package agent

import (
	"regexp"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// antigravityQuotaStallGrace is how long a run may stay silent after its main
// conversation was refused for quota before the backend ends it.
//
// agy normally ends the turn itself: at once when nothing else is running, or
// when the subagents still generating have finished. The grace therefore has to
// outlast one model call that was already in flight. Across 4045 recorded agy
// model calls the longest took 469s.
const antigravityQuotaStallGrace = 10 * time.Minute

// antigravityQuotaErrorRe captures the provider's refusal from the error agy
// logs when a conversation's executor dies:
//
//	E1220 02:09:08.757294 1198 errorreport.go:271] agent executor error:
//	generating and executing: transport error (ResourceExhausted, HTTP 429):
//	<message>: RESOURCE_EXHAUSTED (code 429): <message>
var antigravityQuotaErrorRe = regexp.MustCompile(`(RESOURCE_EXHAUSTED \(code 429\): .+)$`)

// antigravityQuotaStall ends a print-mode run that agy leaves hanging after a
// quota refusal.
//
// When a subagent fails while the main conversation's own model call is in
// flight, agy queues the subagent's error as a message for the main
// conversation. If that call is then refused too, the main executor dies with
// the message still queued, and print mode waits forever for a conversation
// that can no longer become idle. The stream's last event is an error_message
// step with no text and no result follows; only the per-run log names the
// cause. A quota refusal cannot clear by itself within the run, so waiting for
// the idle watchdog only holds the slot and hides the reset time.
//
// Other errors are left alone: a message from a subagent can still wake the
// main conversation and let it recover.
type antigravityQuotaStall struct {
	logPath string
	grace   time.Duration
	stop    func() // ends the run

	mu        sync.Mutex
	timer     *time.Timer
	steps     int // counts observed steps, so a late expiry can tell it is stale
	refusedAt time.Time
	refusal   string
	closed    bool
}

// observe follows one step of the stream. Any step shows the conversation is
// still moving, so it withdraws a pending stop.
func (s *antigravityQuotaStall) observe(step *antigravityStreamStepUpdate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disarmLocked()
	s.steps++
	if s.closed || step.StepType != "error_message" || !antigravityStepTerminal(step.State) {
		return
	}
	refused := s.steps
	s.refusedAt = time.Now()
	s.timer = time.AfterFunc(s.grace, func() { s.expire(refused) })
}

func (s *antigravityQuotaStall) disarmLocked() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}

func (s *antigravityQuotaStall) expire(refused int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.steps != refused {
		return // a later step arrived while this timer was firing
	}
	refusal := readAntigravityQuotaRefusal(s.logPath)
	if refusal == "" {
		return
	}
	s.refusal = antigravityElapseQuotaReset(refusal, time.Since(s.refusedAt))
	s.stop()
}

// close withdraws any pending stop and returns the refusal the run was ended
// for, or "" when it ended for another reason.
func (s *antigravityQuotaStall) close() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disarmLocked()
	s.closed = true
	return s.refusal
}

// readAntigravityQuotaRefusal returns the quota refusal that ended the most
// recent executor in the per-run log, or "" when it died of something else. A
// subagent refused earlier in the run is therefore never blamed for a later,
// unrelated error.
func readAntigravityQuotaRefusal(logPath string) string {
	m := antigravityQuotaErrorRe.FindStringSubmatch(antigravityProviderError(logPath))
	if m == nil || taskfailure.Classify(m[1]) != taskfailure.ReasonAgentProviderQuotaLimit {
		return ""
	}
	return m[1]
}

var antigravityQuotaResetInRe = regexp.MustCompile(`(?i)(\bresets in )((?:\d+h)?(?:\d+m)?(?:\d+s)?)\b`)

// antigravityElapseQuotaReset restates "Resets in <duration>" as of now. The
// daemon and server count that duration from when the run is reported, so the
// time spent waiting has to come off it.
func antigravityElapseQuotaReset(refusal string, elapsed time.Duration) string {
	m := antigravityQuotaResetInRe.FindStringSubmatchIndex(refusal)
	if m == nil {
		return refusal
	}
	wait, err := time.ParseDuration(refusal[m[4]:m[5]])
	if err != nil {
		return refusal
	}
	left := max((wait - elapsed).Round(time.Second), time.Second)
	return refusal[:m[4]] + left.String() + refusal[m[5]:]
}
