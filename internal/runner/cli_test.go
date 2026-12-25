package runner_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/runner"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

func writeFakeCLI(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-cli")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClaudeAdapterParsesStreamAndFlags(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	workDir := t.TempDir()
	bin := writeFakeCLI(t, `
printf '%s\n' "$@" > "`+argsFile+`"
printf 'cwd=%s\n' "$PWD" >> "`+argsFile+`"
cat <<'JSON'
{"type":"system","subtype":"init","model":"claude-sonnet-4-6","written_at":"2026-12-25T00:00:00.000Z"}
{"type":"assistant","timestamp":"2026-12-25T00:00:00.500Z","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_read_input_tokens":50,"output_tokens":20},"content":[{"type":"text","text":"Reading file"},{"type":"tool_use","id":"tu_1","name":"Read","input":{"file_path":"app.py"}}]}}
{"type":"user","timestamp":"2026-12-25T00:00:00.700Z","message":{"content":[{"type":"tool_result","tool_use_id":"tu_1","content":"x = 1"}]}}
{"type":"assistant","timestamp":"2026-12-25T00:00:01.200Z","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":120,"output_tokens":30},"content":[{"type":"text","text":"Fixed the bug."}]}}
{"type":"result","is_error":false,"result":"Fixed the bug.","duration_ms":1200,"total_cost_usd":0.012,"usage":{"input_tokens":220,"cache_read_input_tokens":50,"output_tokens":50}}
JSON
`)

	r := &runner.Claude{Binary: bin, Model: "sonnet", Effort: "high"}
	out, err := r.Run(context.Background(), bench.Case{ID: "c1", Prompt: "-dash prompt"}, workDir)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out.Text != "Fixed the bug." {
		t.Errorf("Text = %q, want Fixed the bug.", out.Text)
	}
	if out.Model != "claude-sonnet-4-6" {
		t.Errorf("Model = %q, want claude-sonnet-4-6", out.Model)
	}
	if out.Duration != 1200*time.Millisecond {
		t.Errorf("Duration = %v, want 1.2s", out.Duration)
	}
	if out.Usage.InputTokens != 270 || out.Usage.OutputTokens != 50 || out.Usage.CostUSD != 0.012 {
		t.Errorf("Usage = %+v", out.Usage)
	}
	if got := out.ToolCalls(); !slices.Equal(got, []string{"Read"}) {
		t.Errorf("ToolCalls = %v, want [Read]", got)
	}
	var toolSpan trace.Span
	for _, s := range out.Spans {
		if s.Kind == trace.SpanTool {
			toolSpan = s
		}
	}
	if toolSpan.Output != "x = 1" || toolSpan.Duration != 200*time.Millisecond {
		t.Errorf("toolSpan = %+v, want output x=1 and duration 200ms", toolSpan)
	}

	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	argsStr := string(rawArgs)
	for _, want := range []string{"--output-format\nstream-json", "--permission-mode\nacceptEdits", "--permission-prompts\nnone", "--model\nsonnet", "--effort\nhigh", "--\n-dash prompt"} {
		if !strings.Contains(argsStr, want) {
			t.Errorf("args missing %q:\n%s", want, argsStr)
		}
	}
	if strings.Contains(argsStr, "dangerously-skip-permissions") || strings.Contains(argsStr, "bypassPermissions") {
		t.Errorf("claude adapter must not bypass permissions:\n%s", argsStr)
	}
}

func TestClaudeAdapterReturnsStructuredAuthError(t *testing.T) {
	bin := writeFakeCLI(t, `
cat <<'JSON'
{"type":"system","subtype":"init","model":"claude-opus"}
{"type":"result","is_error":true,"api_error":"no_credential","result":"Not logged in · Please run /login"}
JSON
exit 1
`)
	r := &runner.Claude{Binary: bin}
	_, err := r.Run(context.Background(), bench.Case{ID: "c1", Prompt: "hi"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Fatalf("err = %v, want structured Not logged in error", err)
	}
}

func TestAgyAdapterParsesStreamAndFlags(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	bin := writeFakeCLI(t, `
printf '%s\n' "$@" > "`+argsFile+`"
cat <<'JSON'
{"event":"init","init":{"cwd":"/tmp","model":"gemini-4-neon","permission_mode":"request-review"}}
{"event":"step_update","step_update":{"step_index":0,"state":"DONE","step_type":"user_input"}}
{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"tool","tool_name":"read_file","duration_seconds":0.25,"tool_info":{"name":"read_file","parameters":{"Path":"app.py"},"output":"x = 1\n"}}}
{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"All "}}
{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"agent_response","text_delta":"fixed.","duration_seconds":1.5,"usage":{"input_tokens":500,"output_tokens":40}}}
{"event":"result","result":{"status":"SUCCESS","response":"All fixed.","duration_seconds":1.8,"usage":{"input_tokens":500,"output_tokens":40}}}
JSON
`)

	r := &runner.Agy{Binary: bin, Model: "gemini-4-neon", Effort: "high"}
	out, err := r.Run(context.Background(), bench.Case{ID: "c1", Prompt: "fix app.py"}, t.TempDir())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out.Text != "All fixed." {
		t.Errorf("Text = %q, want All fixed.", out.Text)
	}
	if out.Model != "gemini-4-neon" {
		t.Errorf("Model = %q, want gemini-4-neon", out.Model)
	}
	if out.Duration != 1800*time.Millisecond {
		t.Errorf("Duration = %v, want 1.8s", out.Duration)
	}
	if out.Usage.InputTokens != 500 || out.Usage.OutputTokens != 40 {
		t.Errorf("Usage = %+v", out.Usage)
	}
	if got := out.ToolCalls(); !slices.Equal(got, []string{"read_file"}) {
		t.Errorf("ToolCalls = %v, want [read_file]", got)
	}
	if len(out.Spans) != 2 || out.Spans[0].Output != "x = 1\n" || out.Spans[1].Output != "All fixed." {
		t.Errorf("Spans = %+v", out.Spans)
	}

	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	argsStr := string(rawArgs)
	for _, want := range []string{"--output-format\nstream-json", "--mode\naccept-edits", "--sandbox", "--no-server", "--model\ngemini-4-neon", "--effort\nhigh", "--print=fix app.py"} {
		if !strings.Contains(argsStr, want) {
			t.Errorf("args missing %q:\n%s", want, argsStr)
		}
	}
	if strings.Contains(argsStr, "dangerously-skip-permissions") {
		t.Errorf("agy adapter must not bypass permissions:\n%s", argsStr)
	}
}

func TestAgyAdapterReturnsErrorEnvelope(t *testing.T) {
	bin := writeFakeCLI(t, `
echo '{"event":"result","result":{"status":"ERROR","error":"invalid model selection"}}'
exit 1
`)
	r := &runner.Agy{Binary: bin}
	_, err := r.Run(context.Background(), bench.Case{ID: "c1", Prompt: "hi"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "invalid model selection") {
		t.Fatalf("err = %v, want invalid model selection error", err)
	}
}
