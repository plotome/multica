package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// agy runs a subagent (invoke_subagent) as its own conversation. Its model
// steps never appear in the parent's stream usage; they are recorded only in
// the subagent's own transcript:
//
//	<appDataDir>/brain/<sub-id>/.system_generated/logs/transcript.jsonl
//
// The parent learns the subagent's id from the tool result agy writes into the
// parent's transcript as a GENERIC record:
//
//	Created the following subagent:
//	{
//	  "conversationId": "<uuid>",
//	  ...
//
// A subagent can invoke its own subagents, and a parent can keep messaging a
// subagent across later Multica runs, so subagents are found by walking every
// transcript from the main conversation, and each run bills only the DONE
// PLANNER_RESPONSE steps it has not billed before.
var antigravitySubagentCreatedRe = regexp.MustCompile(
	`(?m)^Created the following subagent:\s*\{\s*"conversationId":\s*"([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})"`,
)

const antigravitySubagentMarker = "Created the following subagent"

// antigravitySubagentRecord is one transcript line. A PLANNER_RESPONSE with
// status DONE is one model call and carries that call's own token counts
// (not a running total). output_tokens already includes thinking.
type antigravitySubagentRecord struct {
	StepIndex        *int            `json:"step_index"`
	Type             string          `json:"type"`
	Status           string          `json:"status"`
	CreatedAt        string          `json:"created_at"`
	Model            string          `json:"model"`
	InputTokens      int64           `json:"input_tokens"`
	OutputTokens     int64           `json:"output_tokens"`
	CacheReadTokens  int64           `json:"cache_read_tokens"`
	CacheWriteTokens int64           `json:"cache_write_tokens"`
	Content          json.RawMessage `json:"content"`
}

type antigravitySubagentStep struct {
	model     string
	usage     TokenUsage
	createdAt time.Time // zero when absent or unparseable
}

type antigravitySubagentTranscript struct {
	children []string
	steps    map[int]antigravitySubagentStep // last DONE record per step index
}

func antigravityTranscriptPath(appDataDir, conversationID string) string {
	return filepath.Join(appDataDir, "brain", conversationID, ".system_generated", "logs", "transcript.jsonl")
}

// readAntigravitySubagentTranscript reads one transcript. A missing or
// unreadable file returns an error; malformed lines are skipped.
func readAntigravitySubagentTranscript(path string) (antigravitySubagentTranscript, error) {
	f, err := os.Open(path)
	if err != nil {
		return antigravitySubagentTranscript{}, err
	}
	defer f.Close()

	result := antigravitySubagentTranscript{steps: make(map[int]antigravitySubagentStep)}
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := readAgentStreamLine(reader)
		if errors.Is(err, bufio.ErrTooLong) {
			// An oversized record (embedded media) must not hide later steps.
			continue
		}
		if errors.Is(err, io.EOF) {
			return result, nil
		}
		if err != nil {
			return result, err
		}
		isPlanner := strings.Contains(string(line), `"PLANNER_RESPONSE"`)
		isCreation := strings.Contains(string(line), antigravitySubagentMarker)
		if !isPlanner && !isCreation {
			continue
		}
		var rec antigravitySubagentRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		switch {
		case rec.Type == "GENERIC" && isCreation:
			var content string
			if json.Unmarshal(rec.Content, &content) != nil {
				continue
			}
			for _, m := range antigravitySubagentCreatedRe.FindAllStringSubmatch(content, -1) {
				result.children = append(result.children, strings.ToLower(m[1]))
			}
		case rec.Type == "PLANNER_RESPONSE" && strings.EqualFold(rec.Status, "DONE") && rec.StepIndex != nil && *rec.StepIndex >= 0:
			step := antigravitySubagentStep{
				model: rec.Model,
				usage: TokenUsage{
					InputTokens:      nonNegativeTokens(rec.InputTokens),
					OutputTokens:     nonNegativeTokens(rec.OutputTokens),
					CacheReadTokens:  nonNegativeTokens(rec.CacheReadTokens),
					CacheWriteTokens: nonNegativeTokens(rec.CacheWriteTokens),
				},
			}
			if ts, err := time.Parse(time.RFC3339Nano, rec.CreatedAt); err == nil {
				step.createdAt = ts
			}
			// A step rewritten in place keeps its index; the last DONE copy wins.
			result.steps[*rec.StepIndex] = step
		}
	}
}

// antigravitySubagentUsage is the outcome of one settlement.
type antigravitySubagentUsage struct {
	// usage is keyed by the model each subagent step ran on.
	usage map[string]TokenUsage
	// subagents is every subagent conversation reachable from the main one.
	subagents map[string]bool
	// watermarks is the highest settled step index per subagent after this run.
	watermarks map[string]int
}

// settleAntigravitySubagentUsage walks the subagent tree under mainID and bills
// each subagent step exactly once:
//
//   - within a transcript, a step index counts once (its last DONE record);
//   - a step at or below the subagent's watermark was settled by an earlier
//     run and is skipped;
//   - a step created before this run started is skipped too, so history is
//     never billed when the watermark is missing (first run, lost state). agy
//     writes created_at in whole seconds, so the comparison uses the start's
//     second; the watermark covers a previous run that ended in that second.
//
// Missing or unreadable transcripts are reported through logger and skipped;
// settlement never fails the run.
func settleAntigravitySubagentUsage(appDataDir, mainID string, runStart time.Time, watermarks map[string]int, logger *slog.Logger) antigravitySubagentUsage {
	out := antigravitySubagentUsage{subagents: make(map[string]bool), watermarks: make(map[string]int)}
	for id, mark := range watermarks {
		out.watermarks[id] = mark
	}
	mainID = strings.ToLower(strings.TrimSpace(mainID))
	if appDataDir == "" || mainID == "" {
		return out
	}
	floor := runStart.Truncate(time.Second)

	visited := map[string]bool{mainID: true}
	queue := []string{mainID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		path := antigravityTranscriptPath(appDataDir, id)
		transcript, err := readAntigravitySubagentTranscript(path)
		if err != nil {
			if logger != nil {
				logger.Warn("agy subagent usage: transcript unavailable", "conversation_id", id, "main_conversation_id", mainID, "error", err)
			}
			if transcript.steps == nil {
				continue
			}
		}
		for _, child := range transcript.children {
			if !visited[child] {
				visited[child] = true
				out.subagents[child] = true
				queue = append(queue, child)
			}
		}
		if id == mainID {
			// The main conversation is billed from agy's stream.
			continue
		}
		mark, known := out.watermarks[id]
		if !known {
			mark = -1
		}
		next := mark
		for index, step := range transcript.steps {
			if index <= mark {
				continue
			}
			if index > next {
				next = index
			}
			if !step.createdAt.IsZero() && step.createdAt.Before(floor) {
				continue
			}
			model := step.model
			if model == "" {
				model = "unknown"
			}
			out.usage = addTokenUsageByModel(out.usage, model, step.usage)
		}
		if next >= 0 {
			out.watermarks[id] = next
		}
	}
	return out
}

// antigravitySubagentWatermarkPath is the per-main-conversation watermark
// file. It lives in agy's app data directory, next to the transcripts it
// describes, so it follows the conversation on the host that can resume it.
func antigravitySubagentWatermarkPath(appDataDir, mainID string) string {
	return filepath.Join(appDataDir, "multica", "subagent-usage", strings.ToLower(mainID)+".json")
}

type antigravitySubagentWatermarkFile struct {
	Version int `json:"version"`
	// LastBilledStep maps a subagent conversation id to its highest settled
	// step index.
	LastBilledStep map[string]int `json:"last_billed_step"`
}

func loadAntigravitySubagentWatermarks(path string) (map[string]int, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]int{}, nil
	}
	if err != nil {
		return nil, err
	}
	var file antigravitySubagentWatermarkFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	if file.LastBilledStep == nil {
		file.LastBilledStep = map[string]int{}
	}
	return file.LastBilledStep, nil
}

func saveAntigravitySubagentWatermarks(path string, marks map[string]int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(antigravitySubagentWatermarkFile{Version: 1, LastBilledStep: marks})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".watermark-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// collectAntigravitySubagentUsage settles this run's subagent usage for the
// main conversation and persists the advanced watermarks. An unreadable
// watermark file is not trusted: settlement then relies on created_at alone and
// the file is rewritten from what this run observed.
func collectAntigravitySubagentUsage(appDataDir, mainID string, runStart time.Time, logger *slog.Logger) antigravitySubagentUsage {
	if appDataDir == "" || strings.TrimSpace(mainID) == "" {
		return antigravitySubagentUsage{}
	}
	path := antigravitySubagentWatermarkPath(appDataDir, mainID)
	marks, err := loadAntigravitySubagentWatermarks(path)
	if err != nil {
		if logger != nil {
			logger.Warn("agy subagent usage: watermark unreadable; falling back to run start time", "path", path, "error", err)
		}
		marks = map[string]int{}
	}
	settled := settleAntigravitySubagentUsage(appDataDir, mainID, runStart, marks, logger)
	if len(settled.watermarks) > 0 {
		if err := saveAntigravitySubagentWatermarks(path, settled.watermarks); err != nil && logger != nil {
			logger.Warn("agy subagent usage: watermark not saved; next run relies on run start time", "path", path, "error", err)
		}
	}
	return settled
}
