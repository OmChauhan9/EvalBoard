// Package trace holds what a runner observed while an agent handled one case.
package trace

import (
	"strings"
	"time"
)

// SpanKind says what kind of work a span records.
type SpanKind string

const (
	SpanLLM  SpanKind = "llm"
	SpanTool SpanKind = "tool"
)

// Usage records token counts and cost reported by a runner or step. Zero
// values mean the runner did not report that metric.
type Usage struct {
	InputTokens  int     `json:"input_tokens,omitempty"`
	OutputTokens int     `json:"output_tokens,omitempty"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
}

// TotalTokens returns input plus output tokens.
func (u Usage) TotalTokens() int {
	return u.InputTokens + u.OutputTokens
}

// Add returns the sum of u and other.
func (u Usage) Add(other Usage) Usage {
	return Usage{
		InputTokens:  u.InputTokens + other.InputTokens,
		OutputTokens: u.OutputTokens + other.OutputTokens,
		CostUSD:      u.CostUSD + other.CostUSD,
	}
}

// Span is one timed step of an agent run. Start is the offset from the
// beginning of the run.
type Span struct {
	ID       int64         `json:"id,omitempty"`
	Kind     SpanKind      `json:"kind"`
	Name     string        `json:"name"`
	Start    time.Duration `json:"start_ns"`
	Duration time.Duration `json:"duration_ns"`
	Input    string        `json:"input,omitempty"`
	Output   string        `json:"output,omitempty"`
	Failed   bool          `json:"failed,omitempty"`
	Usage    Usage         `json:"usage,omitempty"`
}

// Health summarizes operational signals detected from a trace's tool spans.
type Health struct {
	ToolCalls       int `json:"tool_calls"`
	FailedToolCalls int `json:"failed_tool_calls"`
	RetryLoops      int `json:"retry_loops"`
}

// Output is the full result of running one case: the agent's final text,
// the spans it produced, wall-clock time, optional usage/model metadata,
// and any file diff captured from the case's sandbox.
type Output struct {
	Text       string        `json:"text"`
	Spans      []Span        `json:"spans,omitempty"`
	Duration   time.Duration `json:"duration_ns"`
	Usage      Usage         `json:"usage,omitempty"`
	Model      string        `json:"model,omitempty"`
	SandboxDir string        `json:"-"`
	Diff       string        `json:"diff,omitempty"`
}

// ToolCalls returns the names of the tool spans, in call order.
func (o Output) ToolCalls() []string {
	var names []string
	for _, s := range o.Spans {
		if s.Kind == SpanTool {
			names = append(names, s.Name)
		}
	}
	return names
}

// Analyze inspects tool spans for failed tool invocations and repeated retry
// loops (identical consecutive tool calls or 3+ consecutive failures of the
// same tool).
func Analyze(o Output) Health {
	var (
		h               Health
		prevName        string
		prevInput       string
		sameCallRun     int
		sameFailTool    string
		sameFailRun     int
		inIdenticalLoop bool
		inFailLoop      bool
	)
	for _, s := range o.Spans {
		if s.Kind != SpanTool {
			continue
		}
		h.ToolCalls++
		failed := s.Failed || looksLikeToolError(s.Output)
		if failed {
			h.FailedToolCalls++
		}

		// Detect consecutive identical tool+input calls.
		if s.Name != "" && s.Name == prevName && s.Input != "" && s.Input == prevInput {
			sameCallRun++
			if sameCallRun == 2 && !inIdenticalLoop {
				h.RetryLoops++
				inIdenticalLoop = true
			}
		} else {
			sameCallRun = 1
			inIdenticalLoop = false
		}
		prevName = s.Name
		prevInput = s.Input

		// Detect 3+ consecutive failures on the same tool even with tweaked inputs.
		if failed && s.Name != "" {
			if s.Name == sameFailTool {
				sameFailRun++
			} else {
				sameFailTool = s.Name
				sameFailRun = 1
				inFailLoop = false
			}
			if sameFailRun == 3 && !inFailLoop && !inIdenticalLoop {
				h.RetryLoops++
				inFailLoop = true
			}
		} else {
			sameFailTool = ""
			sameFailRun = 0
			inFailLoop = false
		}
	}
	return h
}

func looksLikeToolError(output string) bool {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{"error:", "fatal:", "panic:", "traceback (most recent call last):"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.Contains(lower, "exit status ") && !strings.Contains(lower, "exit status 0") {
		return true
	}
	return false
}
