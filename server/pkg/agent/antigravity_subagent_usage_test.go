package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	agyMainID       = "0a000000-0000-4000-8000-000000000001"
	agyChildID      = "0a000000-0000-4000-8000-000000000002"
	agyGrandchildID = "0a000000-0000-4000-8000-000000000003"
	agySiblingID    = "0a000000-0000-4000-8000-000000000004"
)

func agyPlanner(step int, created time.Time, model string, input, cacheRead, output int64) string {
	return fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":%q,"input_tokens":%d,"cache_read_tokens":%d,"output_tokens":%d,"thinking":"t"}`,
		step, created.UTC().Format(time.RFC3339), model, input, cacheRead, output)
}

func agyCreated(step int, created time.Time, childID string) string {
	content := "Created At: x\nCompleted At: x\nCreated the following subagent:\n{\n  \"conversationId\": \"" + childID + "\",\n  \"logAbsoluteUri\": \"file:///brain/" + childID + "/.system_generated/logs/transcript.jsonl\"\n}\nThe subagent will send you a message when it has completed its task."
	encoded, _ := json.Marshal(content)
	return fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":%q,"content":%s}`, step, created.UTC().Format(time.RFC3339), encoded)
}

func agySystemMessage(step int, created time.Time) string {
	return fmt.Sprintf(`{"step_index":%d,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"message from parent"}`, step, created.UTC().Format(time.RFC3339))
}

func appendSubagentTranscript(t *testing.T, appDataDir, conversationID string, records ...string) {
	t.Helper()
	f, err := os.OpenFile(antigravityTranscriptPath(appDataDir, conversationID), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(records, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestAntigravitySubagentUsageDedupesRewrittenSteps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedAntigravityTranscript(t, dir, agyMainID, []string{
		agyPlanner(1, start, "main-model", 999, 0, 9), // main: billed from the stream
		agyCreated(2, start.Add(time.Second), agyChildID),
	})
	seedAntigravityTranscript(t, dir, agyChildID, []string{
		agyPlanner(1, start.Add(2*time.Second), "sub-model", 100, 10, 5),
		agyPlanner(1, start.Add(2*time.Second), "sub-model", 100, 10, 5), // same step written again
		agyPlanner(2, start.Add(3*time.Second), "sub-model", 1, 1, 1),
		agyPlanner(2, start.Add(3*time.Second), "sub-model", 200, 20, 7), // rewritten: last copy wins
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"ERROR","created_at":"2026-12-01T10:00:04Z","model":"sub-model","input_tokens":5000}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-01T10:00:05Z","model":"sub-model","input_tokens":30,"cache_read_tokens":0,"cache_write_tokens":4,"output_tokens":2}`,
	})

	got := settleAntigravitySubagentUsage(dir, agyMainID, start, nil, nil)
	want := map[string]TokenUsage{"sub-model": {InputTokens: 330, CacheReadTokens: 30, CacheWriteTokens: 4, OutputTokens: 14}}
	if !reflect.DeepEqual(got.usage, want) {
		t.Fatalf("usage = %#v, want %#v", got.usage, want)
	}
	if got.watermarks[agyChildID] != 4 {
		t.Fatalf("watermark = %d, want 4", got.watermarks[agyChildID])
	}
	if got.subagents[agyMainID] || !got.subagents[agyChildID] {
		t.Fatalf("subagents = %#v, want only the child", got.subagents)
	}
}

func TestAntigravitySubagentUsageRepeatedMessagesInOneRunBillOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	// The parent creates one subagent and then messages it twice more; the
	// creation result may also be recorded more than once.
	seedAntigravityTranscript(t, dir, agyMainID, []string{
		agyCreated(2, at(1), agyChildID),
		agyCreated(2, at(1), agyChildID),
	})
	seedAntigravityTranscript(t, dir, agyChildID, []string{
		agyPlanner(1, at(2), "sub-model", 100, 0, 10),
		agySystemMessage(2, at(3)),
		agyPlanner(3, at(4), "sub-model", 50, 100, 5),
		agySystemMessage(4, at(5)),
		agyPlanner(5, at(6), "sub-model", 60, 150, 6),
	})

	got := collectAntigravitySubagentUsage(dir, agyMainID, start, nil)
	want := map[string]TokenUsage{"sub-model": {InputTokens: 210, CacheReadTokens: 250, OutputTokens: 21}}
	if !reflect.DeepEqual(got.usage, want) {
		t.Fatalf("usage = %#v, want %#v", got.usage, want)
	}
	// Settling again for the same run finds nothing new.
	if again := collectAntigravitySubagentUsage(dir, agyMainID, start, nil); again.usage != nil {
		t.Fatalf("second settlement = %#v, want none", again.usage)
	}
}

func TestAntigravitySubagentUsageContinuedAcrossRunsBillsOnlyNewSteps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedAntigravityTranscript(t, dir, agyMainID, []string{agyCreated(2, run1.Add(time.Second), agyChildID)})
	seedAntigravityTranscript(t, dir, agyChildID, []string{
		agyPlanner(1, run1.Add(2*time.Second), "sub-model", 100, 0, 10),
		agyPlanner(3, run1.Add(5*time.Second), "sub-model", 40, 60, 4),
	})
	first := collectAntigravitySubagentUsage(dir, agyMainID, run1, nil)
	if want := (TokenUsage{InputTokens: 140, CacheReadTokens: 60, OutputTokens: 14}); first.usage["sub-model"] != want {
		t.Fatalf("run 1 = %+v, want %+v", first.usage["sub-model"], want)
	}

	// Run 2 starts within the same second as run 1's last step (agy's
	// created_at has whole-second precision), then messages the subagent again.
	run2 := run1.Add(5*time.Second + 400*time.Millisecond)
	appendSubagentTranscript(t, dir, agyChildID,
		agySystemMessage(4, run2.Add(time.Second)),
		agyPlanner(5, run2.Add(2*time.Second), "sub-model", 70, 140, 7),
	)
	second := collectAntigravitySubagentUsage(dir, agyMainID, run2, nil)
	if want := (map[string]TokenUsage{"sub-model": {InputTokens: 70, CacheReadTokens: 140, OutputTokens: 7}}); !reflect.DeepEqual(second.usage, want) {
		t.Fatalf("run 2 = %#v, want only the new step %#v", second.usage, want)
	}

	// Without the watermark (lost state), created_at still keeps a later run
	// from billing earlier runs' steps.
	if err := os.Remove(antigravitySubagentWatermarkPath(dir, agyMainID)); err != nil {
		t.Fatal(err)
	}
	run3 := run2.Add(time.Minute)
	if third := collectAntigravitySubagentUsage(dir, agyMainID, run3, nil); third.usage != nil {
		t.Fatalf("run 3 without watermark = %#v, want none", third.usage)
	}
}

func TestAntigravitySubagentUsageWalksNestedSubagentsAndModels(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	seedAntigravityTranscript(t, dir, agyMainID, []string{
		agyPlanner(1, at(1), "main-model", 9999, 0, 99),
		agyCreated(2, at(2), agyChildID),
		agyCreated(3, at(2), agySiblingID),
	})
	seedAntigravityTranscript(t, dir, agyChildID, []string{
		agyPlanner(1, at(3), "flash-model", 100, 0, 10),
		agyCreated(2, at(4), agyGrandchildID),
	})
	seedAntigravityTranscript(t, dir, agySiblingID, []string{agyPlanner(1, at(3), "pro-model", 7, 3, 1)})
	// The grandchild's transcript names its ancestors again: a cycle that must
	// neither loop nor bill the main conversation.
	seedAntigravityTranscript(t, dir, agyGrandchildID, []string{
		agyPlanner(1, at(5), "flash-model", 20, 30, 2),
		agyCreated(2, at(6), agyChildID),
		agyCreated(3, at(6), agyMainID),
	})

	got := settleAntigravitySubagentUsage(dir, agyMainID, start, nil, nil)
	want := map[string]TokenUsage{
		"flash-model": {InputTokens: 120, CacheReadTokens: 30, OutputTokens: 12},
		"pro-model":   {InputTokens: 7, CacheReadTokens: 3, OutputTokens: 1},
	}
	if !reflect.DeepEqual(got.usage, want) {
		t.Fatalf("usage = %#v, want %#v", got.usage, want)
	}
	if len(got.subagents) != 3 || got.subagents[agyMainID] {
		t.Fatalf("subagents = %#v, want child, sibling and grandchild", got.subagents)
	}
}

func TestAntigravitySubagentUsageDegradesOnMissingOrCorruptFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	seedAntigravityTranscript(t, dir, agyMainID, []string{
		agyCreated(2, start.Add(time.Second), agyChildID),
		agyCreated(3, start.Add(time.Second), agySiblingID), // never written
	})
	seedAntigravityTranscript(t, dir, agyChildID, []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE",`, // truncated line
		`not json`,
		`{"step_index":"two","type":"PLANNER_RESPONSE","status":"DONE"}`,
		agyPlanner(3, start.Add(2*time.Second), "sub-model", 10, 0, 1),
	})
	watermarkPath := antigravitySubagentWatermarkPath(dir, agyMainID)
	if err := os.MkdirAll(filepath.Dir(watermarkPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(watermarkPath, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := collectAntigravitySubagentUsage(dir, agyMainID, start, logger)
	if want := (map[string]TokenUsage{"sub-model": {InputTokens: 10, OutputTokens: 1}}); !reflect.DeepEqual(got.usage, want) {
		t.Fatalf("usage = %#v, want %#v", got.usage, want)
	}
	for _, msg := range []string{"watermark unreadable", "transcript unavailable"} {
		if !strings.Contains(logs.String(), msg) {
			t.Fatalf("log missing %q:\n%s", msg, logs.String())
		}
	}
	// The rewritten watermark file is valid again.
	if marks, err := loadAntigravitySubagentWatermarks(watermarkPath); err != nil || marks[agyChildID] != 3 {
		t.Fatalf("watermarks = %#v, %v", marks, err)
	}

	// No app data directory or conversation: nothing to settle, nothing written.
	if got := collectAntigravitySubagentUsage("", agyMainID, start, logger); got.usage != nil {
		t.Fatalf("usage without app data dir = %#v", got.usage)
	}
	if got := collectAntigravitySubagentUsage(t.TempDir(), "", start, logger); got.usage != nil {
		t.Fatalf("usage without conversation = %#v", got.usage)
	}
}

// fakeAgySubagentScript streams the main conversation's usage (and one step
// carrying a subagent's conversation id) while the subagent's own steps exist
// only in its transcript under appDataDir.
func fakeAgySubagentScript(appDataDir string) string {
	return `#!/bin/sh
log=""
while [ $# -gt 0 ]; do
  case "$1" in
    --log-file) log="$2"; shift 2 ;;
    *) shift ;;
  esac
done
[ -z "$log" ] || printf '%s\n' 'I0630 14:19:40.582492 1 common.go:156] CLI app data directory: ` + appDataDir + `' 'I0903 12:00:00.000000 1 model_config_manager.go:311] Propagating selected model override to backend: label="main-model"' >> "$log"
cat <<'JSONL'
{"event":"init","conversation_id":"` + agyMainID + `","init":{}}
{"event":"step_update","step_update":{"conversation_id":"` + agyMainID + `","step_index":1,"state":"DONE","step_type":"user_input"}}
{"event":"step_update","step_update":{"conversation_id":"` + agyMainID + `","step_index":2,"state":"DONE","step_type":"subagent","usage":{"input_tokens":1000,"output_tokens":50,"cache_read_tokens":400,"total_tokens":1050}}}
{"event":"step_update","step_update":{"conversation_id":"` + agyChildID + `","step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":100,"output_tokens":10,"total_tokens":110}}}
{"event":"step_update","step_update":{"conversation_id":"` + agyMainID + `","step_index":3,"state":"DONE","step_type":"agent_response","text_delta":"Done\n","usage":{"input_tokens":200,"output_tokens":20,"total_tokens":220}}}
{"event":"result","result":{"conversation_id":"` + agyMainID + `","status":"SUCCESS","response":"Done\n","usage":{"input_tokens":99999,"output_tokens":999,"total_tokens":100998}}}
JSONL
`
}

func runFakeAgySubagent(t *testing.T, appDataDir string) Result {
	t.Helper()
	fakePath := filepath.Join(t.TempDir(), "agy")
	writeTestExecutable(t, fakePath, []byte(fakeAgySubagentScript(appDataDir)))
	backend, err := New("antigravity", Config{ExecutablePath: fakePath, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "prompt-ignored", ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for range session.Messages {
	}
	result, ok := <-session.Result
	if !ok {
		t.Fatal("result channel closed without a value")
	}
	return result
}

func TestAntigravityBackendAddsSubagentUsage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	future := time.Now().Add(time.Hour)
	seedAntigravityTranscript(t, dir, agyMainID, []string{agyCreated(2, future, agyChildID)})
	seedAntigravityTranscript(t, dir, agyChildID, []string{
		agyPlanner(1, future, "flash-model", 100, 0, 10),
		agyPlanner(2, future, "flash-model", 30, 70, 3),
	})

	result := runFakeAgySubagent(t, dir)
	if result.Status != "completed" || result.Output != "Done\n" {
		t.Fatalf("result = %q %q %q", result.Status, result.Output, result.Error)
	}
	// The stream step tagged with the subagent's conversation is left to the
	// transcript settlement, so the subagent is counted exactly once.
	want := map[string]TokenUsage{
		"main-model":  {InputTokens: 1200, OutputTokens: 70, CacheReadTokens: 400},
		"flash-model": {InputTokens: 130, OutputTokens: 13, CacheReadTokens: 70},
	}
	if !reflect.DeepEqual(result.Usage, want) {
		t.Fatalf("usage = %#v, want %#v", result.Usage, want)
	}

	// The next run continuing the same conversation bills no old subagent step.
	again := runFakeAgySubagent(t, dir)
	if want := (map[string]TokenUsage{"main-model": want["main-model"]}); !reflect.DeepEqual(again.Usage, want) {
		t.Fatalf("second run usage = %#v, want main only %#v", again.Usage, want)
	}
}

func TestAntigravityBackendSubagentTranscriptMissingKeepsMainResult(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seedAntigravityTranscript(t, dir, agyMainID, []string{agyCreated(2, time.Now().Add(time.Hour), agyChildID)})

	result := runFakeAgySubagent(t, dir)
	if result.Status != "completed" || result.Output != "Done\n" {
		t.Fatalf("result = %q %q %q", result.Status, result.Output, result.Error)
	}
	want := map[string]TokenUsage{"main-model": {InputTokens: 1200, OutputTokens: 70, CacheReadTokens: 400}}
	if !reflect.DeepEqual(result.Usage, want) {
		t.Fatalf("usage = %#v, want %#v", result.Usage, want)
	}
}
