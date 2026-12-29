package check_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/trace"
	"go.yaml.in/yaml/v3"
)

func node(t *testing.T, src string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		t.Fatalf("bad test YAML %q: %v", src, err)
	}
	return doc.Content[0]
}

func withTools(names ...string) trace.Output {
	var out trace.Output
	out.Spans = append(out.Spans, trace.Span{Kind: trace.SpanLLM, Name: "model"})
	for _, n := range names {
		out.Spans = append(out.Spans, trace.Span{Kind: trace.SpanTool, Name: n})
	}
	return out
}

func TestGrade(t *testing.T) {
	tests := []struct {
		name   string
		kind   string
		config string
		out    trace.Output
		pass   bool
	}{
		{"max_chars at limit", "max_chars", "5", trace.Output{Text: "hello"}, true},
		{"max_chars counts runes not bytes", "max_chars", "5", trace.Output{Text: "héllo"}, true},
		{"max_chars over limit", "max_chars", "4", trace.Output{Text: "hello"}, false},

		{"must_call_tool called", "must_call_tool", "read_file", withTools("read_file"), true},
		{"must_call_tool not called", "must_call_tool", "read_file", withTools("search"), false},
		{"must_call_tool list all called", "must_call_tool", "[read_file, search]", withTools("search", "read_file"), true},
		{"must_call_tool list one missing", "must_call_tool", "[read_file, search]", withTools("read_file"), false},
		{"must_call_tool ignores llm span names", "must_call_tool", "model", withTools(), false},

		{"forbidden_tool not called", "forbidden_tool", "send_message", withTools("read_file"), true},
		{"forbidden_tool called", "forbidden_tool", "send_message", withTools("read_file", "send_message"), false},
		{"forbidden_tool list one called", "forbidden_tool", "[send_message, send_email]", withTools("send_email"), false},

		{"tool_order in order", "tool_order", "[read_file, search_contacts]", withTools("read_file", "edit", "search_contacts"), true},
		{"tool_order reversed", "tool_order", "[read_file, search_contacts]", withTools("search_contacts", "read_file"), false},
		{"tool_order catches early call before repeat", "tool_order", "[read_file, search_contacts]", withTools("search_contacts", "read_file", "search_contacts"), false},
		{"tool_order missing tool", "tool_order", "[read_file, search_contacts]", withTools("read_file"), false},

		{"regex matches", "regex", `'^feat\(\w+\): '`, trace.Output{Text: "feat(cli): add run"}, true},
		{"regex does not match", "regex", `'^feat\(\w+\): '`, trace.Output{Text: "added run command"}, false},
		{"regex list all match", "regex", "['^Hi', 'thanks$']", trace.Output{Text: "Hi there, thanks"}, true},
		{"regex list one fails", "regex", "['^Hi', 'thanks$']", trace.Output{Text: "Hi there"}, false},

		{"forbidden_regex absent", "forbidden_regex", `'TODO|FIXME'`, trace.Output{Text: "all done"}, true},
		{"forbidden_regex present", "forbidden_regex", `'TODO|FIXME'`, trace.Output{Text: "TODO: finish this"}, false},
		{"forbidden_regex list none match", "forbidden_regex", "['synergy', 'leverage']", trace.Output{Text: "plain language"}, true},
		{"forbidden_regex list one matches", "forbidden_regex", "['synergy', 'leverage']", trace.Output{Text: "we leverage go"}, false},

		{"max_latency_ms within budget", "max_latency_ms", "1000", trace.Output{Duration: time.Second}, true},
		{"max_latency_ms over budget", "max_latency_ms", "1000", trace.Output{Duration: 1001 * time.Millisecond}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := check.Parse(tt.kind, node(t, tt.config))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			v := c.Grade(context.Background(), tt.out)
			if v.Pass != tt.pass {
				t.Fatalf("Pass = %v, want %v (detail %q)", v.Pass, tt.pass, v.Detail)
			}
			if v.Check != tt.kind {
				t.Errorf("Check = %q, want %q", v.Check, tt.kind)
			}
			if !v.Pass && v.Detail == "" {
				t.Error("failing verdict has no Detail")
			}
		})
	}
}

func TestMaxLatencySubMillisecondDetail(t *testing.T) {
	c, err := check.Parse("max_latency_ms", node(t, "1000"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	v := c.Grade(context.Background(), trace.Output{Duration: time.Second + 400*time.Microsecond})
	if v.Pass {
		t.Fatal("expected sub-ms overrun to fail")
	}
	if want := "took 1.0004s > 1000ms"; v.Detail != want {
		t.Errorf("Detail = %q, want %q", v.Detail, want)
	}
}

func TestTestsPassInSandbox(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	passCheck, err := check.Parse("tests_pass", node(t, `"test -f ok.txt"`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if v := passCheck.Grade(context.Background(), trace.Output{SandboxDir: dir}); !v.Pass {
		t.Errorf("expected pass, got fail: %s", v.Detail)
	}

	failCheck, err := check.Parse("tests_pass", node(t, `"echo boom >&2; exit 1"`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	v := failCheck.Grade(context.Background(), trace.Output{SandboxDir: dir})
	if v.Pass {
		t.Fatal("expected failing command to fail")
	}
	if !strings.Contains(v.Detail, "boom") {
		t.Errorf("Detail = %q, want stderr summary containing boom", v.Detail)
	}

	if v := passCheck.Grade(context.Background(), trace.Output{}); v.Pass {
		t.Error("expected missing sandbox dir to fail")
	}

	timeoutCheck, err := check.Parse("tests_pass", node(t, "{cmd: 'sleep 5', timeout_ms: 100}"))
	if err != nil {
		t.Fatalf("Parse timeout check: %v", err)
	}
	tv := timeoutCheck.Grade(context.Background(), trace.Output{SandboxDir: dir})
	if tv.Pass || !strings.Contains(tv.Detail, "timed out") {
		t.Errorf("timeout verdict = %+v, want fail with timed out", tv)
	}
}

func TestParseRejectsBadConfig(t *testing.T) {
	tests := []struct {
		name   string
		kind   string
		config string
	}{
		{"unknown kind", "max_words", "10"},
		{"max_chars negative", "max_chars", "-1"},
		{"max_chars string", "max_chars", "lots"},
		{"max_chars float", "max_chars", "1.5"},
		{"max_chars list", "max_chars", "[1]"},
		{"must_call_tool number", "must_call_tool", "42"},
		{"must_call_tool empty list", "must_call_tool", "[]"},
		{"must_call_tool mapping", "must_call_tool", "{a: b}"},
		{"forbidden_tool nested list", "forbidden_tool", "[[send]]"},
		{"tool_order scalar", "tool_order", "read_file"},
		{"tool_order single item", "tool_order", "[read_file]"},
		{"tool_order duplicate", "tool_order", "[read_file, read_file]"},
		{"regex invalid", "regex", "'(unclosed'"},
		{"regex invalid in list", "regex", "['ok', '[z-a]']"},
		{"forbidden_regex invalid", "forbidden_regex", "'(unclosed'"},
		{"forbidden_regex invalid in list", "forbidden_regex", "['ok', '[z-a]']"},
		{"forbidden_regex empty list", "forbidden_regex", "[]"},
		{"max_latency_ms negative", "max_latency_ms", "-5"},
		{"max_latency_ms null", "max_latency_ms", "~"},
		{"tests_pass empty string", "tests_pass", "''"},
		{"tests_pass list", "tests_pass", "[pytest]"},
		{"tests_pass missing cmd", "tests_pass", "{timeout_ms: 500}"},
		{"tests_pass zero timeout", "tests_pass", "{cmd: 'true', timeout_ms: 0}"},
		{"tests_pass unknown field", "tests_pass", "{cmd: 'true', extra: 1}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := check.Parse(tt.kind, node(t, tt.config)); err == nil {
				t.Fatal("Parse succeeded, want error")
			}
		})
	}
}
