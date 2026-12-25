// Package trace holds what a runner observed while an agent handled one case.
package trace

import "time"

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
	Kind     SpanKind      `json:"kind"`
	Name     string        `json:"name"`
	Start    time.Duration `json:"start_ns"`
	Duration time.Duration `json:"duration_ns"`
	Input    string        `json:"input,omitempty"`
	Output   string        `json:"output,omitempty"`
	Usage    Usage         `json:"usage,omitempty"`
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
