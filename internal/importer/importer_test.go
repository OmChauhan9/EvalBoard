package importer_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/importer"
	"go.yaml.in/yaml/v3"
)

func TestParseClaudeLocalSessionDeduplicatesUsageAndTracksErrors(t *testing.T) {
	jsonl := strings.Join([]string{
		`{"type":"user","sessionId":"sess-1","cwd":"/Users/dev/app","gitBranch":"fix/auth","timestamp":"2026-12-28T10:00:00Z","message":{"role":"user","content":"Fix the auth bug"}}`,
		`{"type":"assistant","sessionId":"sess-1","effort":"high","timestamp":"2026-12-28T10:00:02Z","message":{"id":"msg_1","model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_read_input_tokens":50,"output_tokens":30},"content":[{"type":"text","text":"Let me inspect auth.go"}]}}`,
		`{"type":"assistant","sessionId":"sess-1","timestamp":"2026-12-28T10:00:02.100Z","message":{"id":"msg_1","model":"claude-sonnet-4-6","usage":{"input_tokens":100,"cache_read_input_tokens":50,"output_tokens":30},"content":[{"type":"tool_use","id":"tu_1","name":"Read","input":{"path":"auth.go"}}]}}`,
		`{"type":"user","sessionId":"sess-1","timestamp":"2026-12-28T10:00:02.500Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"Error: permission denied","is_error":true}]}}`,
		`{"type":"assistant","sessionId":"sess-1","timestamp":"2026-12-28T10:00:04Z","message":{"id":"msg_2","model":"claude-sonnet-4-6","usage":{"input_tokens":120,"output_tokens":40},"content":[{"type":"text","text":"Done fixing auth.go."}]}}`,
		`{"type":"cost-state","sessionId":"sess-1","totalCostUSD":0.015,"totalDuration":4200}`,
	}, "\n")

	sess, err := importer.ParseReader(strings.NewReader(jsonl))
	if err != nil {
		t.Fatalf("ParseReader: %v", err)
	}
	if sess.Source != "claude" || sess.Format != "claude-session" {
		t.Errorf("source/format = %q/%q", sess.Source, sess.Format)
	}
	if sess.Model != "claude-sonnet-4-6" || sess.Effort != "high" || sess.GitBranch != "fix/auth" {
		t.Errorf("metadata = %+v", sess)
	}
	if sess.Prompt != "Fix the auth bug" || sess.Output.Text != "Done fixing auth.go." {
		t.Errorf("prompt=%q text=%q", sess.Prompt, sess.Output.Text)
	}
	// msg_1 usage (150 in, 30 out) counted once + msg_2 (120 in, 40 out) = 270 in, 70 out.
	if sess.Output.Usage.InputTokens != 270 || sess.Output.Usage.OutputTokens != 70 || sess.Output.Usage.CostUSD != 0.015 {
		t.Errorf("usage = %+v, want 270/70/$0.015", sess.Output.Usage)
	}
	if sess.Output.Duration != 4200*time.Millisecond {
		t.Errorf("duration = %v, want 4.2s", sess.Output.Duration)
	}
	if sess.Health.ToolCalls != 1 || sess.Health.FailedToolCalls != 1 {
		t.Errorf("health = %+v, want 1 tool call, 1 failed", sess.Health)
	}
}

func TestParseAgyLocalTranscript(t *testing.T) {
	jsonl := strings.Join([]string{
		`{"type":"USER_INPUT","created_at":"2026-12-28T11:00:00Z","step_index":0,"status":"DONE","content":"Review handler.go"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-28T11:00:03Z","step_index":1,"status":"DONE","model":"gemini-4-neon-high","input_tokens":800,"output_tokens":120,"tool_calls":[{"name":"read_file","args":{"Path":"handler.go"}}]}`,
		`{"type":"GENERIC","created_at":"2026-12-28T11:00:03.200Z","step_index":2,"status":"DONE","content":"package handler"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-28T11:00:05Z","step_index":3,"status":"DONE","model":"gemini-4-neon-high","input_tokens":950,"output_tokens":90,"content":"Found SQL injection on line 3."}`,
	}, "\n")

	sess, err := importer.ParseReader(strings.NewReader(jsonl))
	if err != nil {
		t.Fatalf("ParseReader: %v", err)
	}
	if sess.Source != "agy" || sess.Format != "agy-transcript" {
		t.Errorf("source/format = %q/%q", sess.Source, sess.Format)
	}
	if sess.Model != "gemini-4-neon-high" || sess.Output.Text != "Found SQL injection on line 3." {
		t.Errorf("model=%q text=%q", sess.Model, sess.Output.Text)
	}
	if got := sess.Output.ToolCalls(); !slices.Equal(got, []string{"read_file"}) {
		t.Errorf("tool calls = %v", got)
	}
	if sess.Output.Usage.InputTokens != 1750 || sess.Output.Usage.OutputTokens != 210 {
		t.Errorf("usage = %+v", sess.Output.Usage)
	}
	if sess.Output.Duration != 5*time.Second {
		t.Errorf("duration = %v, want 5s", sess.Output.Duration)
	}
}

func TestParseStreamJSONFormatsReuseRunnerParsers(t *testing.T) {
	agyStream := strings.Join([]string{
		`{"event":"init","init":{"model":"gemini-4-neon"}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"tool","tool_name":"read_file","duration_seconds":0.1,"tool_info":{"name":"read_file","parameters":{"p":"a"},"output":"ok"}}}`,
		`{"event":"result","result":{"status":"SUCCESS","response":"clean","duration_seconds":1.2,"usage":{"input_tokens":100,"output_tokens":20}}}`,
	}, "\n")
	sess, err := importer.ParseReader(strings.NewReader(agyStream))
	if err != nil {
		t.Fatalf("agy-stream: %v", err)
	}
	if sess.Format != "agy-stream" || sess.Output.Text != "clean" {
		t.Errorf("sess = %+v", sess)
	}

	claudeStream := strings.Join([]string{
		`{"type":"system","subtype":"init","model":"claude-opus","session_id":"s99","cwd":"/tmp/repo"}`,
		`{"type":"result","is_error":false,"result":"all good","duration_ms":800,"total_cost_usd":0.01,"usage":{"input_tokens":50,"output_tokens":10}}`,
	}, "\n")
	sess, err = importer.ParseReader(strings.NewReader(claudeStream))
	if err != nil {
		t.Fatalf("claude-stream: %v", err)
	}
	if sess.Format != "claude-stream" || sess.SessionID != "s99" || sess.Output.Text != "all good" {
		t.Errorf("sess = %+v", sess)
	}
}

func TestDiscoverAndValidateImportPath(t *testing.T) {
	root := t.TempDir()
	claudeDir := filepath.Join(root, "claude", "-Users-dev-proj")
	agyDir := filepath.Join(root, "agy", "conv-42", ".system_generated", "logs")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agyDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cPath := filepath.Join(claudeDir, "abc.jsonl")
	aPath := filepath.Join(agyDir, "transcript.jsonl")
	if err := os.WriteFile(cPath, []byte(`{"type":"user","sessionId":"abc","cwd":"/Users/dev/proj","message":{"content":"hello claude"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(aPath, []byte(`{"type":"USER_INPUT","content":"hello agy"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Make agy transcript newer so ordering is deterministic.
	now := time.Now()
	_ = os.Chtimes(cPath, now.Add(-time.Minute), now.Add(-time.Minute))
	_ = os.Chtimes(aPath, now, now)

	roots := []importer.DiscoveryRoot{
		{Source: "claude", Dir: filepath.Join(root, "claude")},
		{Source: "agy", Dir: filepath.Join(root, "agy"), FileName: "transcript.jsonl"},
	}
	sessions, err := importer.Discover(roots, 10)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("got %d sessions, want 2", len(sessions))
	}
	if sessions[0].Source != "agy" || sessions[0].SessionID != "conv-42" || sessions[0].PromptPreview != "hello agy" {
		t.Errorf("sessions[0] = %+v", sessions[0])
	}
	if sessions[1].Source != "claude" || sessions[1].Project != "proj" || sessions[1].PromptPreview != "hello claude" {
		t.Errorf("sessions[1] = %+v", sessions[1])
	}

	if err := importer.ValidateImportPath(cPath, roots); err != nil {
		t.Errorf("ValidateImportPath valid file failed: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "other.jsonl")
	_ = os.WriteFile(outside, []byte("{}\n"), 0o644)
	if err := importer.ValidateImportPath(outside, roots); err == nil {
		t.Error("ValidateImportPath accepted file outside discovery roots")
	}
}

func TestGradeChecksSkipsTestsPassWithoutSandbox(t *testing.T) {
	var n1, n2 yaml.Node
	_ = yaml.Unmarshal([]byte("50"), &n1)
	_ = yaml.Unmarshal([]byte(`"go test ./..."`), &n2)
	c1, _ := check.Parse("max_chars", n1.Content[0])
	c2, _ := check.Parse("tests_pass", n2.Content[0])

	sess, err := importer.ParseReader(strings.NewReader(`{"type":"USER_INPUT","content":"hi"}` + "\n" + `{"type":"PLANNER_RESPONSE","content":"short"}` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	verdicts := importer.GradeChecks(context.Background(), sess.Output, []check.Check{c1, c2})
	if len(verdicts) != 1 || verdicts[0].Check != "max_chars" || !verdicts[0].Pass {
		t.Errorf("verdicts = %+v, want only passing max_chars", verdicts)
	}
}

func TestDiscoverProjectsAndListSessions(t *testing.T) {
	root := t.TempDir()
	projA := filepath.Join(root, "claude", "-Users-dev-Alpha")
	nestedA := filepath.Join(projA, "subagents")
	projB := filepath.Join(root, "claude", "-Users-dev-Beta")
	agyDir := filepath.Join(root, "agy", "conv-old", ".system_generated", "logs")
	for _, d := range []string{nestedA, projB, agyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	sA1 := filepath.Join(projA, "old.jsonl")
	sA2 := filepath.Join(projA, "new.jsonl")
	sANested := filepath.Join(nestedA, "sub.jsonl")
	sB := filepath.Join(projB, "only.jsonl")
	sAgy := filepath.Join(agyDir, "transcript.jsonl")

	write := func(p, body string, mod time.Time) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, mod, mod)
	}
	base := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	write(sA1, `{"type":"user","sessionId":"a1","cwd":"/Users/dev/Alpha","message":{"content":"old alpha"}}`, base)
	write(sA2, `{"type":"user","sessionId":"a2","cwd":"/Users/dev/Alpha","message":{"content":"new alpha"}}`, base.Add(40*24*time.Hour))
	write(sANested, `{"type":"user","sessionId":"sub","cwd":"/Users/dev/Alpha","message":{"content":"subagent"}}`, base.Add(41*24*time.Hour))
	write(sB, `{"type":"user","sessionId":"b1","cwd":"/Users/dev/Beta","message":{"content":"beta"}}`, base.Add(10*24*time.Hour))
	write(sAgy, `{"type":"USER_INPUT","content":"older agy session"}`, base.Add(5*24*time.Hour))

	roots := []importer.DiscoveryRoot{
		{Source: "claude", Dir: filepath.Join(root, "claude")},
		{Source: "agy", Dir: filepath.Join(root, "agy"), FileName: "transcript.jsonl"},
	}
	imported := map[string]bool{importer.CanonicalPath(sA1): true}

	projects, err := importer.DiscoverProjects(roots, false, imported)
	if err != nil {
		t.Fatalf("DiscoverProjects: %v", err)
	}
	if len(projects) != 3 {
		t.Fatalf("got %d projects, want 3: %+v", len(projects), projects)
	}
	if projects[0].Name != "Alpha" || projects[0].SessionCount != 2 || projects[0].NestedCount != 1 || projects[0].ImportedCount != 1 {
		t.Errorf("projects[0] = %+v, want Alpha 2 sessions, 1 nested, 1 imported", projects[0])
	}

	// Listing Alpha + Beta without nested returns 3 sessions, marking sA1 as already imported.
	sessions, err := importer.ListProjectSessions([]string{projA, projB}, roots, false, imported)
	if err != nil {
		t.Fatalf("ListProjectSessions: %v", err)
	}
	if len(sessions) != 3 {
		t.Fatalf("got %d sessions, want 3", len(sessions))
	}
	var dupCount int
	for _, s := range sessions {
		if s.AlreadyImported {
			dupCount++
		}
	}
	if dupCount != 1 {
		t.Errorf("AlreadyImported count = %d, want 1", dupCount)
	}

	// Including nested picks up sub.jsonl too.
	withNested, err := importer.ListProjectSessions([]string{projA}, roots, true, imported)
	if err != nil {
		t.Fatalf("ListProjectSessions nested: %v", err)
	}
	if len(withNested) != 3 {
		t.Errorf("with nested got %d, want 3", len(withNested))
	}

	// Directory outside roots must be rejected.
	if _, err := importer.ListProjectSessions([]string{t.TempDir()}, roots, false, imported); err == nil {
		t.Error("expected outside dir to be rejected")
	}

	// Symlinked directory import and relative-vs-absolute CanonicalPath.
	linkDir := filepath.Join(t.TempDir(), "proj-link")
	if err := os.Symlink(projA, linkDir); err != nil {
		t.Fatal(err)
	}
	collected, err := importer.CollectFilesInDir(linkDir, false)
	if err != nil || len(collected) != 2 {
		t.Fatalf("CollectFilesInDir(symlink) = %v, %v; want 2 files", collected, err)
	}
	t.Chdir(filepath.Dir(projA))
	if got, want := importer.CanonicalPath(filepath.Join(filepath.Base(projA), "a1.jsonl")), importer.CanonicalPath(filepath.Join(projA, "a1.jsonl")); got != want {
		t.Errorf("CanonicalPath relative=%q != absolute=%q", got, want)
	}
}

func TestShallowTranscriptPath(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("transcript.jsonl", []byte(`{"type":"PLANNER_RESPONSE","content":"hi"}`), 0600); err != nil {
		t.Fatal(err)
	}
	session, err := importer.ParseFile("transcript.jsonl")
	if err != nil || session.SessionID != "" {
		t.Fatalf("unexpected inferred ID %q, %v", session.SessionID, err)
	}
}
