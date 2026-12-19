// Package trace holds what a runner observed while an agent handled one case.
package trace

import "time"

// SpanKind says what kind of work a span records.
type SpanKind string

const (
	SpanLLM  SpanKind = "llm"
	SpanTool SpanKind = "tool"
)

// Span is one timed step of an agent run. Start is the offset from the
// beginning of the run.
type Span struct {
	Kind     SpanKind
	Name     string
	Start    time.Duration
	Duration time.Duration
	Input    string
	Output   string
}

// Output is the full result of running one case: the agent's final text,
// the spans it produced, and the wall-clock time of the whole run.
type Output struct {
	Text     string
	Spans    []Span
	Duration time.Duration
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
