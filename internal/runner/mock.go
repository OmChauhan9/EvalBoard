package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

// Mock replays each case's scripted mock block instead of calling a model.
// It never sleeps: span timings are synthesized from latency_ms, so the same
// case always yields the same trace.
type Mock struct{}

func (Mock) Name() string { return "mock" }

func (Mock) Run(ctx context.Context, c bench.Case, workDir string) (trace.Output, error) {
	if err := ctx.Err(); err != nil {
		return trace.Output{}, err
	}
	reply := bench.MockResponse{Text: "Mock response for " + c.ID + "."}
	if c.Mock != nil {
		reply = *c.Mock
	}

	if workDir != "" && len(reply.Files) > 0 {
		for rel, content := range reply.Files {
			if !filepath.IsLocal(rel) {
				return trace.Output{}, fmt.Errorf("mock file path %q escapes sandbox", rel)
			}
			dst := filepath.Join(workDir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return trace.Output{}, fmt.Errorf("write mock file %s: %w", rel, err)
			}
			if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
				return trace.Output{}, fmt.Errorf("write mock file %s: %w", rel, err)
			}
		}
	}

	usage := trace.Usage{
		InputTokens:  reply.InputTokens,
		OutputTokens: reply.OutputTokens,
		CostUSD:      reply.CostUSD,
	}
	total := time.Duration(reply.LatencyMs) * time.Millisecond
	step := total / time.Duration(1+len(reply.ToolCalls))
	spans := []trace.Span{{
		Kind:     trace.SpanLLM,
		Name:     "mock-model",
		Duration: step,
		Input:    c.Prompt,
		Output:   reply.Text,
		Usage:    usage,
	}}
	for i, tool := range reply.ToolCalls {
		spans = append(spans, trace.Span{
			Kind:     trace.SpanTool,
			Name:     tool,
			Start:    time.Duration(i+1) * step,
			Duration: step,
		})
	}
	return trace.Output{
		Text:     reply.Text,
		Spans:    spans,
		Duration: total,
		Usage:    usage,
		Model:    "mock-model",
	}, nil
}
