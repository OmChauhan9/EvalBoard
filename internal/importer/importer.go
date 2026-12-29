// Package importer parses completed local agent transcripts (Claude Code
// project JSONL, Claude stream-json, Antigravity/T3 transcript.jsonl, and
// agy stream-json) into EvalBoard's trace format and discovers local sessions.
package importer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/runner"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

const (
	maxTranscriptBytes = 50 << 20 // 50 MiB cap for a single transcript file
	maxLineBytes       = 4 << 20
)

// ParsedSession is the normalized result of importing one local transcript.
type ParsedSession struct {
	Source    string       `json:"source"` // "claude" or "agy"
	Format    string       `json:"format"` // "claude-session", "claude-stream", "agy-transcript", "agy-stream"
	SessionID string       `json:"session_id,omitempty"`
	CWD       string       `json:"cwd,omitempty"`
	GitBranch string       `json:"git_branch,omitempty"`
	Model     string       `json:"model,omitempty"`
	Effort    string       `json:"effort,omitempty"`
	StartedAt time.Time    `json:"started_at"`
	Prompt    string       `json:"prompt,omitempty"`
	Output    trace.Output `json:"output"`
	Health    trace.Health `json:"health"`
}

// ParseFile reads and parses a local JSONL transcript file.
func ParseFile(path string) (ParsedSession, error) {
	f, err := os.Open(path)
	if err != nil {
		return ParsedSession{}, err
	}
	defer f.Close()
	sess, err := ParseReader(io.LimitReader(f, maxTranscriptBytes))
	if err != nil {
		return ParsedSession{}, err
	}
	if sess.SessionID == "" {
		sess.SessionID = inferSessionID(path)
	}
	return sess, nil
}

// ParseReader auto-detects the transcript format and parses it into a
// ParsedSession with normalized trace spans, usage, and trace-health metrics.
func ParseReader(r io.Reader) (ParsedSession, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxTranscriptBytes))
	if err != nil {
		return ParsedSession{}, err
	}
	format := detectFormat(data)
	var (
		sess     ParsedSession
		parseErr error
	)
	switch format {
	case "agy-stream":
		sess, parseErr = parseAgyStreamSession(data)
	case "claude-stream":
		sess, parseErr = parseClaudeStreamSession(data)
	case "agy-transcript":
		sess, parseErr = parseAgyTranscript(data)
	case "claude-session":
		sess, parseErr = parseClaudeSession(data)
	default:
		return ParsedSession{}, fmt.Errorf("unrecognized transcript format (expected Claude Code or Antigravity JSONL)")
	}
	if parseErr != nil {
		return ParsedSession{}, parseErr
	}
	sess.Format = format
	sess.Health = trace.Analyze(sess.Output)
	if sess.Model == "" {
		sess.Model = sess.Output.Model
	}
	if sess.Output.Model == "" {
		sess.Output.Model = sess.Model
	}
	if sess.StartedAt.IsZero() {
		sess.StartedAt = time.Now().UTC()
	}
	return sess, nil
}

// GradeChecks evaluates deterministic checks against an imported trace. Checks
// that require an active sandbox directory (tests_pass) are skipped when
// out.SandboxDir is empty.
func GradeChecks(ctx context.Context, out trace.Output, checks []check.Check) []check.Verdict {
	var verdicts []check.Verdict
	for _, ch := range checks {
		if ch.Kind() == "tests_pass" && out.SandboxDir == "" {
			continue
		}
		verdicts = append(verdicts, ch.Grade(ctx, out))
	}
	return verdicts
}

func detectFormat(data []byte) string {
	scanner := newScanner(data)
	var (
		hasAgyEvent     bool
		hasAgyLocal     bool
		hasClaudeResult bool
		hasClaudeLocal  bool
	)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var probe struct {
			Event string `json:"event"`
			Type  string `json:"type"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			continue
		}
		switch probe.Event {
		case "init", "step_update", "result":
			hasAgyEvent = true
		}
		switch probe.Type {
		case "USER_INPUT", "PLANNER_RESPONSE", "GENERIC", "SYSTEM_MESSAGE":
			hasAgyLocal = true
		case "result":
			hasClaudeResult = true
		case "assistant", "user", "cost-state", "system":
			hasClaudeLocal = true
		}
	}
	switch {
	case hasAgyEvent:
		return "agy-stream"
	case hasAgyLocal:
		return "agy-transcript"
	case hasClaudeResult:
		return "claude-stream"
	case hasClaudeLocal:
		return "claude-session"
	default:
		return ""
	}
}

func parseAgyStreamSession(data []byte) (ParsedSession, error) {
	out, err := runner.ParseAgyStream(bytes.NewReader(data), 0)
	if err != nil {
		return ParsedSession{}, err
	}
	return ParsedSession{
		Source: "agy",
		Model:  out.Model,
		Output: out,
	}, nil
}

func parseClaudeStreamSession(data []byte) (ParsedSession, error) {
	out, err := runner.ParseClaudeStream(bytes.NewReader(data), 0)
	if err != nil {
		return ParsedSession{}, err
	}
	// Best-effort metadata extraction (session_id, cwd, started_at).
	var sess ParsedSession
	sess.Source = "claude"
	sess.Model = out.Model
	sess.Output = out
	scanner := newScanner(data)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var meta struct {
			SessionID string `json:"session_id"`
			CWD       string `json:"cwd"`
			WrittenAt string `json:"written_at"`
			Timestamp string `json:"timestamp"`
		}
		if json.Unmarshal(line, &meta) != nil {
			continue
		}
		if sess.SessionID == "" {
			sess.SessionID = meta.SessionID
		}
		if sess.CWD == "" {
			sess.CWD = meta.CWD
		}
		if sess.StartedAt.IsZero() {
			sess.StartedAt = parseTime(meta.Timestamp, meta.WrittenAt)
		}
	}
	return sess, nil
}

type agyTranscriptLine struct {
	Type            string `json:"type"`
	Status          string `json:"status"`
	Content         string `json:"content"`
	Thinking        string `json:"thinking"`
	Model           string `json:"model"`
	CreatedAt       string `json:"created_at"`
	StepIndex       int    `json:"step_index"`
	InputTokens     int    `json:"input_tokens"`
	OutputTokens    int    `json:"output_tokens"`
	CacheReadTokens int    `json:"cache_read_tokens"`
	ToolCalls       []struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"tool_calls"`
}

func parseAgyTranscript(data []byte) (ParsedSession, error) {
	scanner := newScanner(data)
	var (
		sess             ParsedSession
		firstTime        time.Time
		lastTime         time.Time
		pendingToolSpans []int
		linesParsed      int
	)
	sess.Source = "agy"

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var row agyTranscriptLine
		if err := json.Unmarshal(line, &row); err != nil {
			continue
		}
		linesParsed++

		ts := parseTime(row.CreatedAt)
		if !ts.IsZero() {
			if firstTime.IsZero() {
				firstTime = ts
				sess.StartedAt = ts
			}
		}
		offset := durationBetween(firstTime, ts)
		stepDur := durationBetween(lastTime, ts)

		switch row.Type {
		case "USER_INPUT":
			if sess.Prompt == "" && strings.TrimSpace(row.Content) != "" {
				sess.Prompt = truncateText(strings.TrimSpace(row.Content), 300)
			}
			pendingToolSpans = nil
		case "PLANNER_RESPONSE":
			pendingToolSpans = nil
			if row.Model != "" && sess.Model == "" {
				sess.Model = row.Model
			}
			usage := trace.Usage{
				InputTokens:  row.InputTokens,
				OutputTokens: row.OutputTokens,
			}
			sess.Output.Usage = sess.Output.Usage.Add(usage)
			if strings.TrimSpace(row.Content) != "" {
				sess.Output.Text = strings.TrimSpace(row.Content)
			}
			llmStart := offset
			if stepDur > 0 && offset >= stepDur {
				llmStart = offset - stepDur
			}
			sess.Output.Spans = append(sess.Output.Spans, trace.Span{
				Kind:     trace.SpanLLM,
				Name:     nonEmpty(row.Model, nonEmpty(sess.Model, "agy")),
				Start:    llmStart,
				Duration: stepDur,
				Output:   strings.TrimSpace(row.Content),
				Usage:    usage,
			})
			for _, tc := range row.ToolCalls {
				idx := len(sess.Output.Spans)
				sess.Output.Spans = append(sess.Output.Spans, trace.Span{
					Kind:  trace.SpanTool,
					Name:  tc.Name,
					Start: offset,
					Input: compactJSON(tc.Args),
				})
				pendingToolSpans = append(pendingToolSpans, idx)
			}
		case "GENERIC":
			// Tool result rows immediately follow PLANNER_RESPONSE tool_calls.
			if len(pendingToolSpans) > 0 {
				idx := pendingToolSpans[0]
				pendingToolSpans = pendingToolSpans[1:]
				sess.Output.Spans[idx].Output = row.Content
				if stepDur > 0 {
					sess.Output.Spans[idx].Duration = stepDur
				}
				if isErrorStatus(row.Status) {
					sess.Output.Spans[idx].Failed = true
				}
			}
		}
		if !ts.IsZero() {
			lastTime = ts
		}
	}
	if err := scanner.Err(); err != nil {
		return ParsedSession{}, err
	}
	if linesParsed == 0 {
		return ParsedSession{}, fmt.Errorf("empty antigravity transcript")
	}
	if !firstTime.IsZero() && !lastTime.IsZero() && lastTime.After(firstTime) {
		sess.Output.Duration = lastTime.Sub(firstTime)
	}
	return sess, nil
}

type claudeLocalRow struct {
	Type          string  `json:"type"`
	SessionID     string  `json:"sessionId"`
	CWD           string  `json:"cwd"`
	GitBranch     string  `json:"gitBranch"`
	Effort        string  `json:"effort"`
	Timestamp     string  `json:"timestamp"`
	TotalCostUSD  float64 `json:"totalCostUSD"`
	TotalDuration float64 `json:"totalDuration"` // milliseconds in Claude cost-state
	Message       *struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			InputTokens              int `json:"input_tokens"`
			OutputTokens             int `json:"output_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func parseClaudeSession(data []byte) (ParsedSession, error) {
	scanner := newScanner(data)
	var (
		sess        ParsedSession
		firstTime   time.Time
		lastTime    time.Time
		seenMsgID   = map[string]bool{}
		toolSpanIdx = map[string]int{}
		toolStart   = map[string]time.Time{}
		linesParsed int
	)
	sess.Source = "claude"

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var row claudeLocalRow
		if err := json.Unmarshal(line, &row); err != nil {
			continue
		}
		linesParsed++

		if sess.SessionID == "" && row.SessionID != "" {
			sess.SessionID = row.SessionID
		}
		if sess.CWD == "" && row.CWD != "" {
			sess.CWD = row.CWD
		}
		if sess.GitBranch == "" && row.GitBranch != "" {
			sess.GitBranch = row.GitBranch
		}
		if sess.Effort == "" && row.Effort != "" {
			sess.Effort = row.Effort
		}

		ts := parseTime(row.Timestamp)
		if !ts.IsZero() && firstTime.IsZero() {
			firstTime = ts
			sess.StartedAt = ts
		}
		offset := durationBetween(firstTime, ts)
		stepDur := durationBetween(lastTime, ts)

		switch row.Type {
		case "cost-state":
			if row.TotalCostUSD > 0 {
				sess.Output.Usage.CostUSD = row.TotalCostUSD
			}
			if row.TotalDuration > 0 {
				sess.Output.Duration = time.Duration(row.TotalDuration * float64(time.Millisecond))
			}
		case "user":
			if row.Message == nil {
				continue
			}
			if sess.Prompt == "" {
				if txt := extractPlainMessageText(row.Message.Content); txt != "" {
					sess.Prompt = truncateText(txt, 300)
				}
			}
			for _, b := range parseBlocks(row.Message.Content) {
				if b.Type != "tool_result" || b.ToolUseID == "" {
					continue
				}
				idx, ok := toolSpanIdx[b.ToolUseID]
				if !ok {
					continue
				}
				sess.Output.Spans[idx].Output = extractContentText(b.Content)
				if b.IsError {
					sess.Output.Spans[idx].Failed = true
				}
				if started, ok := toolStart[b.ToolUseID]; ok && !ts.IsZero() && ts.After(started) {
					sess.Output.Spans[idx].Duration = ts.Sub(started)
				}
			}
		case "assistant":
			if row.Message == nil {
				continue
			}
			model := row.Message.Model
			if model == "<synthetic>" {
				model = ""
			}
			if model != "" && sess.Model == "" {
				sess.Model = model
			}

			// Claude local transcripts can write multiple JSONL rows per message ID
			// (e.g. text row + tool_use row); count message.usage once per message ID.
			var rowUsage trace.Usage
			if row.Message.Usage != nil && (row.Message.ID == "" || !seenMsgID[row.Message.ID]) {
				if row.Message.ID != "" {
					seenMsgID[row.Message.ID] = true
				}
				rowUsage = trace.Usage{
					InputTokens: row.Message.Usage.InputTokens +
						row.Message.Usage.CacheCreationInputTokens +
						row.Message.Usage.CacheReadInputTokens,
					OutputTokens: row.Message.Usage.OutputTokens,
				}
				sess.Output.Usage = sess.Output.Usage.Add(rowUsage)
			}

			blocks := parseBlocks(row.Message.Content)
			var texts []string
			for _, b := range blocks {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					texts = append(texts, strings.TrimSpace(b.Text))
				}
			}
			msgText := strings.Join(texts, "\n")
			if msgText != "" {
				sess.Output.Text = msgText
			}
			if msgText != "" || rowUsage.TotalTokens() > 0 {
				llmStart := offset
				if stepDur > 0 && offset >= stepDur {
					llmStart = offset - stepDur
				}
				sess.Output.Spans = append(sess.Output.Spans, trace.Span{
					Kind:     trace.SpanLLM,
					Name:     nonEmpty(model, nonEmpty(sess.Model, "claude")),
					Start:    llmStart,
					Duration: stepDur,
					Output:   msgText,
					Usage:    rowUsage,
				})
			}
			for _, b := range blocks {
				if b.Type != "tool_use" {
					continue
				}
				idx := len(sess.Output.Spans)
				sess.Output.Spans = append(sess.Output.Spans, trace.Span{
					Kind:  trace.SpanTool,
					Name:  b.Name,
					Start: offset,
					Input: compactJSON(b.Input),
				})
				if b.ID != "" {
					toolSpanIdx[b.ID] = idx
					if !ts.IsZero() {
						toolStart[b.ID] = ts
					}
				}
			}
		}
		if !ts.IsZero() {
			lastTime = ts
		}
	}
	if err := scanner.Err(); err != nil {
		return ParsedSession{}, err
	}
	if linesParsed == 0 {
		return ParsedSession{}, fmt.Errorf("empty claude transcript")
	}
	if sess.Output.Duration == 0 && !firstTime.IsZero() && !lastTime.IsZero() && lastTime.After(firstTime) {
		sess.Output.Duration = lastTime.Sub(firstTime)
	}
	return sess, nil
}

func newScanner(data []byte) *bufio.Scanner {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), maxLineBytes)
	return sc
}

func parseBlocks(raw json.RawMessage) []claudeBlock {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	var blocks []claudeBlock
	_ = json.Unmarshal(raw, &blocks)
	return blocks
}

func extractPlainMessageText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var parts []string
	for _, b := range parseBlocks(raw) {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, strings.TrimSpace(b.Text))
		}
	}
	return strings.Join(parts, "\n")
}

func extractContentText(raw json.RawMessage) string {
	if s := extractPlainMessageText(raw); s != "" {
		return s
	}
	return compactJSON(raw)
}

func compactJSON(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var dst bytes.Buffer
	if err := json.Compact(&dst, raw); err != nil {
		return string(raw)
	}
	return dst.String()
}

func parseTime(values ...string) time.Time {
	for _, v := range values {
		if v == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t
		}
	}
	return time.Time{}
}

func durationBetween(a, b time.Time) time.Duration {
	if a.IsZero() || b.IsZero() || !b.After(a) {
		return 0
	}
	return b.Sub(a)
}

func isErrorStatus(status string) bool {
	s := strings.ToUpper(strings.TrimSpace(status))
	return s == "ERROR" || s == "FAILED" || s == "CANCELED"
}

func truncateText(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-3]) + "..."
}

func nonEmpty(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}
