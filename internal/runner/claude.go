package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

// Claude runs cases through the locally authenticated Claude Code CLI in
// non-interactive stream-json mode without bypassing permissions.
type Claude struct {
	Binary string
	Model  string
	Effort string
}

func (*Claude) Name() string { return "claude" }

func (c *Claude) Run(ctx context.Context, bc bench.Case, workDir string) (trace.Output, error) {
	if err := ctx.Err(); err != nil {
		return trace.Output{}, err
	}
	bin := c.Binary
	if bin == "" {
		bin = "claude"
	}
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--no-session-persistence",
		"--permission-mode", "acceptEdits",
		"--permission-prompts", "none",
	}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	if c.Effort != "" {
		args = append(args, "--effort", c.Effort)
	}
	args = append(args, "--", bc.Prompt)

	res := runCLI(ctx, workDir, bin, args)
	if ctx.Err() != nil {
		return trace.Output{}, ctx.Err()
	}

	out, parseErr := parseClaudeStream(bytes.NewReader(res.stdout), res.duration)
	if parseErr != nil {
		var cliErr *structuredCLIError
		if errors.As(parseErr, &cliErr) {
			return trace.Output{}, cliErr
		}
		if res.err != nil {
			return trace.Output{}, formatCLIError(bin, res)
		}
		return trace.Output{}, fmt.Errorf("parse claude stream: %w", parseErr)
	}
	if res.err != nil {
		return trace.Output{}, formatCLIError(bin, res)
	}
	if out.Model == "" {
		out.Model = c.Model
	}
	return out, nil
}

type structuredCLIError struct {
	msg string
}

func (e *structuredCLIError) Error() string { return e.msg }

type claudeEvent struct {
	Type         string         `json:"type"`
	Subtype      string         `json:"subtype"`
	Model        string         `json:"model"`
	Timestamp    string         `json:"timestamp"`
	WrittenAt    string         `json:"written_at"`
	Message      *claudeMessage `json:"message"`
	IsError      bool           `json:"is_error"`
	APIError     string         `json:"api_error"`
	Result       string         `json:"result"`
	DurationMs   int64          `json:"duration_ms"`
	TotalCostUSD float64        `json:"total_cost_usd"`
	Usage        *claudeUsage   `json:"usage"`
}

type claudeMessage struct {
	Model   string          `json:"model"`
	Content []claudeContent `json:"content"`
	Usage   *claudeUsage    `json:"usage"`
}

type claudeContent struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

type claudeUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

func (u *claudeUsage) toTrace(cost float64) trace.Usage {
	if u == nil {
		return trace.Usage{CostUSD: cost}
	}
	return trace.Usage{
		InputTokens:  u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens,
		OutputTokens: u.OutputTokens,
		CostUSD:      cost,
	}
}

func parseClaudeStream(r io.Reader, wall time.Duration) (trace.Output, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)

	var (
		out         trace.Output
		firstTime   time.Time
		lastTime    time.Time
		textParts   []string
		eventsSeen  int
		sawResult   bool
		toolSpanIdx = map[string]int{}
		toolStart   = map[string]time.Time{}
	)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev claudeEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		eventsSeen++
		ts := parseEventTime(ev.Timestamp, ev.WrittenAt)
		if !ts.IsZero() && firstTime.IsZero() {
			firstTime = ts
		}
		offset := time.Duration(0)
		if !ts.IsZero() && !firstTime.IsZero() && ts.After(firstTime) {
			offset = ts.Sub(firstTime)
		}

		switch ev.Type {
		case "system":
			if ev.Model != "" {
				out.Model = ev.Model
			}
		case "assistant":
			if ev.Message == nil {
				continue
			}
			model := ev.Message.Model
			if model == "" || model == "<synthetic>" {
				model = out.Model
			} else if out.Model == "" {
				out.Model = model
			}

			var msgTexts []string
			var stepDur time.Duration
			if !ts.IsZero() && !lastTime.IsZero() && ts.After(lastTime) {
				stepDur = ts.Sub(lastTime)
			}
			for _, block := range ev.Message.Content {
				switch block.Type {
				case "text":
					if block.Text != "" {
						msgTexts = append(msgTexts, block.Text)
						textParts = append(textParts, block.Text)
					}
				case "tool_use":
					idx := len(out.Spans)
					out.Spans = append(out.Spans, trace.Span{
						Kind:  trace.SpanTool,
						Name:  block.Name,
						Start: offset,
						Input: compactJSON(block.Input),
					})
					if block.ID != "" {
						toolSpanIdx[block.ID] = idx
						if !ts.IsZero() {
							toolStart[block.ID] = ts
						}
					}
				}
			}
			msgText := strings.Join(msgTexts, "\n")
			msgUsage := ev.Message.Usage.toTrace(0)
			if msgText != "" || msgUsage.TotalTokens() > 0 {
				llmStart := offset
				if stepDur > 0 && offset >= stepDur {
					llmStart = offset - stepDur
				}
				// Insert LLM span before any tool_use spans emitted in the same turn.
				llmSpan := trace.Span{
					Kind:     trace.SpanLLM,
					Name:     nonEmpty(model, "claude"),
					Start:    llmStart,
					Duration: stepDur,
					Output:   msgText,
					Usage:    msgUsage,
				}
				insertAt := len(out.Spans)
				for _, block := range ev.Message.Content {
					if block.Type == "tool_use" && block.ID != "" {
						if idx, ok := toolSpanIdx[block.ID]; ok && idx < insertAt {
							insertAt = idx
						}
					}
				}
				if insertAt < len(out.Spans) {
					out.Spans = append(out.Spans, trace.Span{})
					copy(out.Spans[insertAt+1:], out.Spans[insertAt:])
					out.Spans[insertAt] = llmSpan
					for id, idx := range toolSpanIdx {
						if idx >= insertAt {
							toolSpanIdx[id] = idx + 1
						}
					}
				} else {
					out.Spans = append(out.Spans, llmSpan)
				}
			}
		case "user":
			if ev.Message == nil {
				continue
			}
			for _, block := range ev.Message.Content {
				if block.Type != "tool_result" || block.ToolUseID == "" {
					continue
				}
				idx, ok := toolSpanIdx[block.ToolUseID]
				if !ok {
					continue
				}
				out.Spans[idx].Output = extractToolResultText(block.Content)
				if started, ok := toolStart[block.ToolUseID]; ok && !ts.IsZero() && ts.After(started) {
					out.Spans[idx].Duration = ts.Sub(started)
				}
			}
		case "result":
			sawResult = true
			if ev.IsError {
				msg := strings.TrimSpace(ev.Result)
				if msg == "" {
					msg = ev.APIError
				}
				if msg == "" {
					msg = "unknown error"
				}
				return trace.Output{}, &structuredCLIError{msg: "claude error: " + msg}
			}
			if ev.Result != "" {
				out.Text = ev.Result
			}
			if ev.DurationMs > 0 {
				out.Duration = time.Duration(ev.DurationMs) * time.Millisecond
			}
			out.Usage = ev.Usage.toTrace(ev.TotalCostUSD)
		}
		if !ts.IsZero() {
			lastTime = ts
		}
	}
	if err := scanner.Err(); err != nil {
		return trace.Output{}, err
	}
	if eventsSeen == 0 || !sawResult {
		return trace.Output{}, fmt.Errorf("incomplete stream (saw %d events, result=%v)", eventsSeen, sawResult)
	}
	if out.Text == "" {
		out.Text = strings.Join(textParts, "\n")
	}
	if out.Duration == 0 {
		out.Duration = wall
	}
	return out, nil
}

func parseEventTime(candidates ...string) time.Time {
	for _, raw := range candidates {
		if raw == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return t
		}
	}
	return time.Time{}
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

func extractToolResultText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err == nil && len(blocks) > 0 {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	return compactJSON(raw)
}

func nonEmpty(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}
