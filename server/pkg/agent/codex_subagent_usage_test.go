package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// codexSubagentRollout writes a rollout in the YYYY/MM/DD layout. Lines are
// written as given so each test controls ordering and timestamps exactly.
func codexSubagentRollout(t *testing.T, home, id string, meta map[string]any, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "12", "01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	meta["id"] = id
	head, err := json.Marshal(map[string]any{"timestamp": "2026-12-01T00:00:00Z", "type": "session_meta", "payload": meta})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-12-01T00-00-00-"+id+".jsonl")
	body := string(head) + "\n" + strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func guardianMeta(parent string) map[string]any {
	return map[string]any{
		"session_id":       parent,
		"parent_thread_id": parent,
		"source":           map[string]any{"subagent": map[string]any{"other": "guardian"}},
		"thread_source":    "guardian_review",
	}
}

func codexTurnContext(ts time.Time, model string) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"turn_context","payload":{"model":%q}}`, ts.UTC().Format(time.RFC3339Nano), model)
}

func codexTotal(ts time.Time, input, cached, output int64) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":%d,"reasoning_output_tokens":1,"total_tokens":%d},"last_token_usage":{"input_tokens":1,"output_tokens":1}}}}`,
		ts.UTC().Format(time.RFC3339Nano), input, cached, output, input+output)
}

func TestCodexSubagentUsageBillsOnlyGrowthAfterRunStart(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	// The guardian was already used by an earlier run (baseline 1000/400/50),
	// then reviewed three more times in this run, with one snapshot repeated.
	codexSubagentRollout(t, home, "guardian-1", guardianMeta("main"),
		codexTurnContext(at(-60), "codex-auto-review"),
		codexTotal(at(-50), 1000, 400, 50),
		codexTurnContext(at(5), "codex-auto-review"),
		codexTotal(at(6), 1500, 800, 80),
		codexTotal(at(6), 1500, 800, 80), // repeated snapshot
		codexTurnContext(at(10), "codex-auto-review"),
		codexTotal(at(11), 2100, 1300, 120),
		codexTotal(at(11), 2100, 1300, 120),
	)

	got := scanCodexSubagentUsage(start, home, "main")
	// final - baseline = (2100-1000, 1300-400, 120-50); input excludes cache reads.
	want := map[string]TokenUsage{"codex-auto-review": {InputTokens: 1100 - 900, CacheReadTokens: 900, OutputTokens: 70}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %#v, want %#v", got, want)
	}
}

// A line with a large tool result used to end the scan and drop every total
// recorded after it.
func TestCodexSubagentUsageReadsPastOversizedLines(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	codexSubagentRollout(t, home, "worker", guardianMeta("main"),
		codexTurnContext(at(1), "gpt-5.5"),
		codexTotal(at(2), 100, 0, 10),
		`{"type":"response_item","payload":{"output":"`+strings.Repeat("x", 2<<20)+`"}}`,
		codexTotal(at(3), 300, 0, 30),
	)

	got := scanCodexSubagentUsage(start, home, "main")
	want := map[string]TokenUsage{"gpt-5.5": {InputTokens: 300, OutputTokens: 30}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %#v, want %#v", got, want)
	}
}

func TestCodexSubagentUsageSplitsContinuationAcrossRuns(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	run1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	run2 := run1.Add(10 * time.Minute)
	path := codexSubagentRollout(t, home, "worker", map[string]any{
		"session_id":       "main",
		"parent_thread_id": "main",
		"source":           map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": "main", "depth": 1}}},
	},
		codexTurnContext(run1.Add(time.Second), "gpt-6-astra"),
		codexTotal(run1.Add(2*time.Second), 300, 0, 30),
		codexTotal(run1.Add(3*time.Second), 700, 200, 60),
	)
	// Run 1 settles when it ends.
	first := scanCodexSubagentUsage(run1, home, "main")

	// The next run sends the same subagent more input.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(strings.Join([]string{
		codexTurnContext(run2.Add(time.Second), "gpt-6-astra"),
		codexTotal(run2.Add(2*time.Second), 1200, 600, 90),
		codexTotal(run2.Add(2*time.Second), 1200, 600, 90),
	}, "\n") + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	second := scanCodexSubagentUsage(run2, home, "main")
	if want := (TokenUsage{InputTokens: 500, CacheReadTokens: 200, OutputTokens: 60}); first["gpt-6-astra"] != want {
		t.Fatalf("run 1 = %+v, want %+v", first["gpt-6-astra"], want)
	}
	if want := (TokenUsage{InputTokens: 100, CacheReadTokens: 400, OutputTokens: 30}); second["gpt-6-astra"] != want {
		t.Fatalf("run 2 = %+v, want only growth after its start %+v", second["gpt-6-astra"], want)
	}
	// Together the runs bill exactly the final cumulative total once.
	sum := addTokenUsageByModel(addTokenUsageByModel(nil, "m", first["gpt-6-astra"]), "m", second["gpt-6-astra"])["m"]
	if want := (TokenUsage{InputTokens: 600, CacheReadTokens: 600, OutputTokens: 90}); sum != want {
		t.Fatalf("run1+run2 = %+v, want final total %+v", sum, want)
	}
}

func TestCodexSubagentUsageAttributesGrowthToModelInEffect(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	codexSubagentRollout(t, home, "worker", guardianMeta("main"),
		codexTurnContext(at(1), "gpt-6-astra-mini"),
		codexTotal(at(2), 100, 0, 10),
		codexTurnContext(at(3), "gpt-6-astra"),
		codexTotal(at(4), 250, 50, 30),
	)

	got := scanCodexSubagentUsage(start, home, "main")
	want := map[string]TokenUsage{
		"gpt-6-astra-mini": {InputTokens: 100, OutputTokens: 10},
		"gpt-6-astra":      {InputTokens: 100, CacheReadTokens: 50, OutputTokens: 20},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %#v, want %#v", got, want)
	}
}

func TestCodexSubagentUsageOwnershipAndExclusions(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	usage := func(input int64) []string {
		return []string{codexTurnContext(at(1), "sub-model"), codexTotal(at(2), input, 0, 0)}
	}
	// The main thread's own rollout: never read by the subagent scan.
	codexSubagentRollout(t, home, "main", map[string]any{"source": "vscode"}, usage(100000)...)
	// A top-level thread of another task sharing the sessions store.
	codexSubagentRollout(t, home, "other-main", map[string]any{"source": "vscode"}, usage(200000)...)
	// Owned: direct child, and a grandchild linked only through its parent.
	codexSubagentRollout(t, home, "child", guardianMeta("main"), usage(10)...)
	codexSubagentRollout(t, home, "grandchild", map[string]any{
		"parent_thread_id": "child",
		"source":           map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"depth": 2}}},
	}, usage(20)...)
	// A subagent string source (e.g. "review") is still a subagent.
	codexSubagentRollout(t, home, "review", map[string]any{"session_id": "main", "source": map[string]any{"subagent": "review"}}, usage(40)...)
	// Not owned: another thread's guardian, and a parent cycle that never reaches main.
	codexSubagentRollout(t, home, "foreign", guardianMeta("other-main"), usage(300000)...)
	codexSubagentRollout(t, home, "cycle-a", map[string]any{"parent_thread_id": "cycle-b", "source": map[string]any{"subagent": "x"}}, usage(400000)...)
	codexSubagentRollout(t, home, "cycle-b", map[string]any{"parent_thread_id": "cycle-a", "source": map[string]any{"subagent": "x"}}, usage(500000)...)

	got := scanCodexSubagentUsage(start, home, "main")
	want := map[string]TokenUsage{"sub-model": {InputTokens: 70}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %#v, want only owned subagents %#v", got, want)
	}
}

func TestCodexResultUsageMapAddsSubagentsWithoutDoubleCountingMain(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	codexSubagentRollout(t, home, "main", map[string]any{"source": "vscode"},
		codexTurnContext(at(1), "gpt-6-astra"),
		codexTotal(at(2), 900, 100, 90),
	)
	codexSubagentRollout(t, home, "guardian", guardianMeta("main"),
		codexTurnContext(at(3), "codex-auto-review"),
		codexTotal(at(4), 50, 10, 5),
	)
	codexSubagentRollout(t, home, "helper", guardianMeta("main"),
		codexTurnContext(at(3), "gpt-6-astra"),
		codexTotal(at(4), 30, 0, 3),
	)

	// JSON-RPC usage for the main thread is authoritative; subagents add on top.
	rpc := TokenUsage{InputTokens: 800, CacheReadTokens: 100, OutputTokens: 90}
	got := codexResultUsageMap(start, home, "main", false, "gpt-6-astra", rpc)
	want := map[string]TokenUsage{
		"gpt-6-astra":       {InputTokens: 830, CacheReadTokens: 100, OutputTokens: 93},
		"codex-auto-review": {InputTokens: 40, CacheReadTokens: 10, OutputTokens: 5},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage map = %#v, want %#v", got, want)
	}

	// When JSON-RPC carried nothing, the main rollout fallback and the subagent
	// rollouts are still disjoint.
	got = codexResultUsageMap(start, home, "main", false, "", TokenUsage{})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("session fallback usage map = %#v, want %#v", got, want)
	}
}

func TestCodexSubagentUsageTimestampLessSnapshotsFollowBoundary(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	untimed := func(input int64) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d}}}}`, input)
	}
	codexSubagentRollout(t, home, "guardian", guardianMeta("main"),
		untimed(100), // before any post-start timestamp: baseline only
		codexTurnContext(start.Add(time.Second), "m"),
		untimed(160),
	)
	got := scanCodexSubagentUsage(start, home, "main")
	if want := (map[string]TokenUsage{"m": {InputTokens: 60}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %#v, want %#v", got, want)
	}
}

func TestCodexSubagentUsageMissingOrMalformedRolloutsAreIgnored(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if got := scanCodexSubagentUsage(start, filepath.Join(t.TempDir(), "absent"), "main"); got != nil {
		// codexSessionRoot may fall back to ~/.codex; the scan must still only
		// bill rollouts owned by this synthetic thread ID.
		t.Fatalf("usage for missing home = %#v, want none", got)
	}
	home := t.TempDir()
	codexSubagentRollout(t, home, "guardian", guardianMeta("main"), "{not json", `{"type":"event_msg","payload":{"type":"token_count","info":null}}`)
	if got := scanCodexSubagentUsage(start, home, "main"); got != nil {
		t.Fatalf("usage = %#v, want none", got)
	}
}

// Subagent usage notifications on the shared app-server connection must not be
// folded into the main thread's live usage; the rollout scan is their only path.
func TestCodexSubagentTokenUsageNotificationIgnored(t *testing.T) {
	t.Parallel()
	c, _, _ := newTestCodexClient(t)
	c.notificationProtocol = "raw"
	c.threadID = "thr_main"
	c.handleRawNotification("turn/started", map[string]any{"threadId": "thr_main", "turn": map[string]any{"id": "turn-main"}})
	c.handleRawNotification("turn/started", map[string]any{"threadId": "thr_sub", "turn": map[string]any{"id": "turn-sub"}})
	if got := c.activeTurnID(); got != "turn-main" {
		t.Fatalf("subagent turn/started replaced main turn: %q", got)
	}
	c.handleRawNotification("thread/tokenUsage/updated", codexThreadTokenUsageParams(
		"thr_sub", "turn-main",
		map[string]any{"inputTokens": float64(5000), "outputTokens": float64(50)},
		map[string]any{"inputTokens": float64(5000), "outputTokens": float64(50)},
	))
	c.handleRawNotification("thread/tokenUsage/updated", codexThreadTokenUsageParams(
		"thr_main", "turn-main",
		map[string]any{"inputTokens": float64(100), "outputTokens": float64(10)},
		map[string]any{"inputTokens": float64(100), "outputTokens": float64(10)},
	))
	c.usageMu.Lock()
	got := c.usage
	c.usageMu.Unlock()
	if want := (TokenUsage{InputTokens: 100, OutputTokens: 10}); got != want {
		t.Fatalf("main usage = %+v, want %+v", got, want)
	}
}
