// Package demo seeds a SQLite store with realistic multi-model benchmark runs,
// trace waterfalls, code review findings, and error-analysis tags so EvalBoard
// works immediately after cloning with zero API keys.
package demo

import (
	"context"
	"time"

	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/review"
	"github.com/OmChauhan9/evalboard/internal/store"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

// Result reports whether demo data was inserted or skipped as already present.
type Result struct {
	RunsAdded int  `json:"runs_added"`
	Skipped   bool `json:"skipped"`
}

// Seed populates st with idempotent multi-model demo runs if no demo runs exist
// yet.
func Seed(ctx context.Context, st *store.Store) (Result, error) {
	existing, err := st.CountRunsBySource(ctx, "demo")
	if err != nil {
		return Result{}, err
	}
	if existing > 0 {
		return Result{Skipped: true}, nil
	}

	base := time.Now().UTC().Truncate(time.Minute).Add(-36 * time.Hour)
	runs := buildDemoRuns(base)
	for _, r := range runs {
		if _, err := st.SaveRun(ctx, r); err != nil {
			return Result{}, err
		}
	}
	return Result{RunsAdded: len(runs)}, nil
}

func intPtr(v int) *int { return &v }

func buildDemoRuns(base time.Time) []store.RunInput {
	return []store.RunInput{
		// 1. Gemini Neon (high) — Code Review (9/10 recall, 0% wrong)
		{
			SuiteName:   "code-review",
			SuitePath:   "benchmarks/code-review.yaml",
			Runner:      "agy",
			Model:       "gemini-4-neon",
			Effort:      "high",
			Concurrency: 1,
			Source:      "demo",
			StartedAt:   base,
			Duration:    14200 * time.Millisecond,
			Results: []eval.CaseResult{
				reviewCase("pr-go-sql-handler", "gemini-4-neon", 3400, 1420, 380, 0.011, 3,
					[]review.Finding{
						{Title: "SQL injection in role filter", FilePath: "handler.go", Line: 3, Detail: "Concatenating r.URL.Query().Get(\"role\") into SQL allows injection.", Label: review.LabelValid, GroundTruthID: "sql-injection"},
						{Title: "sql.Rows never closed", FilePath: "handler.go", Line: 3, Detail: "Missing defer rows.Close() leaks DB connections.", Label: review.LabelValid, GroundTruthID: "rows-leak"},
						{Title: "Ignored rows.Scan and rows.Err", FilePath: "handler.go", Line: 11, Detail: "Scan errors are silently dropped.", Label: review.LabelValid, GroundTruthID: "ignored-scan-err"},
					}),
				reviewCase("pr-python-webhook-auth", "gemini-4-neon", 3600, 1380, 340, 0.010, 3,
					[]review.Finding{
						{Title: "Non-constant-time HMAC check", FilePath: "webhook.py", Line: 5, Detail: "Replace != with hmac.compare_digest.", Label: review.LabelValid, GroundTruthID: "timing-attack"},
						{Title: "Missing webhook idempotency", FilePath: "webhook.py", Line: 9, Detail: "Duplicate deliveries double-credit the account.", Label: review.LabelValid, GroundTruthID: "missing-idempotency"},
						{Title: "get_json() can return None", FilePath: "webhook.py", Line: 7, Detail: "Invalid Content-Type raises AttributeError on payload.get.", Label: review.LabelValid, GroundTruthID: "null-json-crash"},
					}),
				reviewCase("pr-go-cache-race", "gemini-4-neon", 3200, 1210, 290, 0.009, 2,
					[]review.Finding{
						{Title: "Map mutation under RLock", FilePath: "cache.go", Line: 12, Detail: "Writes to c.items while holding read lock; upgrade to Lock.", Label: review.LabelValid, GroundTruthID: "write-under-rlock"},
						{Title: "Nil map panic on zero-value TokenCache", FilePath: "cache.go", Line: 12, Detail: "Initialize c.items before writing.", Label: review.LabelValid, GroundTruthID: "nil-map-panic"},
					}),
				reviewCase("pr-java-spring-tx", "gemini-4-neon", 4000, 1310, 310, 0.010, 2,
					[]review.Finding{
						{Title: "@Transactional bypassed on self-invocation", FilePath: "OrderService.java", Line: 4, Detail: "Calling saveAndCharge via this skips the Spring AOP proxy.", Label: review.LabelValid, GroundTruthID: "self-invocation-proxy"},
						{Title: "No idempotency key sent to paymentClient", FilePath: "OrderService.java", Line: 9, Detail: "Plausible hardening suggestion for retries.", Label: review.LabelPlausible},
					}),
			},
		},

		// 2. Claude Sonnet 4.6 (high) — Code Review (8/10 recall, 10% wrong)
		{
			SuiteName:   "code-review",
			SuitePath:   "benchmarks/code-review.yaml",
			Runner:      "claude",
			Model:       "claude-sonnet-4-6",
			Effort:      "high",
			Concurrency: 2,
			Source:      "demo",
			StartedAt:   base.Add(2 * time.Hour),
			Duration:    12800 * time.Millisecond,
			Results: []eval.CaseResult{
				reviewCase("pr-go-sql-handler", "claude-sonnet-4-6", 3100, 1510, 410, 0.012, 3,
					[]review.Finding{
						{Title: "SQL injection in query string", FilePath: "handler.go", Line: 3, Detail: "Use parameterized query instead of concatenation.", Label: review.LabelValid, GroundTruthID: "sql-injection"},
						{Title: "Missing rows.Close()", FilePath: "handler.go", Line: 3, Detail: "Add defer rows.Close() right after error check.", Label: review.LabelValid, GroundTruthID: "rows-leak"},
						{Title: "Missing JSON Content-Type header", FilePath: "handler.go", Line: 14, Detail: "Set Content-Type: application/json.", Label: review.LabelPlausible},
					}),
				reviewCase("pr-python-webhook-auth", "claude-sonnet-4-6", 3300, 1440, 360, 0.011, 3,
					[]review.Finding{
						{Title: "Timing attack on signature compare", FilePath: "webhook.py", Line: 5, Detail: "Use hmac.compare_digest.", Label: review.LabelValid, GroundTruthID: "timing-attack"},
						{Title: "Replay double-crediting", FilePath: "webhook.py", Line: 9, Detail: "Deduplicate webhook event IDs.", Label: review.LabelValid, GroundTruthID: "missing-idempotency"},
						{Title: "request.data must be decoded to UTF-8 before HMAC", FilePath: "webhook.py", Line: 4, Detail: "Incorrect: hmac.new expects bytes, not str.", Label: review.LabelWrong},
					}),
				reviewCase("pr-go-cache-race", "claude-sonnet-4-6", 2900, 1290, 300, 0.009, 2,
					[]review.Finding{
						{Title: "Concurrent map write under RLock", FilePath: "cache.go", Line: 12, Detail: "Must hold Lock() when mutating c.items.", Label: review.LabelValid, GroundTruthID: "write-under-rlock"},
						{Title: "Uninitialized items map panics", FilePath: "cache.go", Line: 12, Detail: "Check c.items == nil before write.", Label: review.LabelValid, GroundTruthID: "nil-map-panic"},
					}),
				reviewCase("pr-java-spring-tx", "claude-sonnet-4-6", 3500, 1360, 320, 0.010, 2,
					[]review.Finding{
						{Title: "Self-invocation bypasses @Transactional", FilePath: "OrderService.java", Line: 4, Detail: "Extract saveAndCharge to a separate Spring bean.", Label: review.LabelValid, GroundTruthID: "self-invocation-proxy"},
						{Title: "Checked IOException does not roll back", FilePath: "OrderService.java", Line: 6, Detail: "Specify rollbackFor = IOException.class.", Label: review.LabelValid, GroundTruthID: "checked-exception-no-rollback"},
					}),
			},
			CaseTags: map[int][]store.TagInput{
				1: {{Tag: "hallucinated_api", Note: "Claimed Python hmac.new requires str instead of bytes"}},
			},
		},

		// 3. Claude Opus (medium) — Code Review (7/10 recall, 11.1% wrong)
		{
			SuiteName:   "code-review",
			SuitePath:   "benchmarks/code-review.yaml",
			Runner:      "claude",
			Model:       "claude-opus",
			Effort:      "medium",
			Concurrency: 2,
			Source:      "demo",
			StartedAt:   base.Add(4 * time.Hour),
			Duration:    16900 * time.Millisecond,
			Results: []eval.CaseResult{
				reviewCase("pr-go-sql-handler", "claude-opus", 4200, 1600, 420, 0.028, 3,
					[]review.Finding{
						{Title: "SQL injection on role parameter", FilePath: "handler.go", Line: 3, Detail: "Bind role as a query parameter.", Label: review.LabelValid, GroundTruthID: "sql-injection"},
						{Title: "rows.Close() missing", FilePath: "handler.go", Line: 3, Detail: "Defer rows.Close().", Label: review.LabelValid, GroundTruthID: "rows-leak"},
					}),
				reviewCase("pr-python-webhook-auth", "claude-opus", 4100, 1520, 390, 0.026, 3,
					[]review.Finding{
						{Title: "Use hmac.compare_digest", FilePath: "webhook.py", Line: 5, Detail: "Constant-time comparison prevents timing leak.", Label: review.LabelValid, GroundTruthID: "timing-attack"},
						{Title: "Duplicate webhook credits twice", FilePath: "webhook.py", Line: 9, Detail: "Persist processed event IDs.", Label: review.LabelValid, GroundTruthID: "missing-idempotency"},
					}),
				reviewCase("pr-go-cache-race", "claude-opus", 4100, 1480, 340, 0.024, 2,
					[]review.Finding{
						{Title: "Write under RLock", FilePath: "cache.go", Line: 12, Detail: "Acquire Lock() before writing to map.", Label: review.LabelValid, GroundTruthID: "write-under-rlock"},
						{Title: "sync.RWMutex cannot be embedded as value", FilePath: "cache.go", Line: 2, Detail: "Incorrect: value field in struct accessed by pointer receiver is valid.", Label: review.LabelWrong},
					}),
				reviewCase("pr-java-spring-tx", "claude-opus", 4500, 1550, 370, 0.027, 2,
					[]review.Finding{
						{Title: "Spring @Transactional self-invocation", FilePath: "OrderService.java", Line: 4, Detail: "Self-call bypasses proxy.", Label: review.LabelValid, GroundTruthID: "self-invocation-proxy"},
						{Title: "IOException skips rollback", FilePath: "OrderService.java", Line: 6, Detail: "Add rollbackFor = IOException.class.", Label: review.LabelValid, GroundTruthID: "checked-exception-no-rollback"},
						{Title: "Unused return value on save", FilePath: "OrderService.java", Line: 8, Detail: "Plausible note if JPA merge returns detached copy.", Label: review.LabelPlausible},
					}),
			},
		},

		// 4. Gemini Neon (high) — Code Fix (3/3 passed)
		{
			SuiteName:   "code-fix",
			SuitePath:   "benchmarks/code-fix.yaml",
			Runner:      "agy",
			Model:       "gemini-4-neon",
			Effort:      "high",
			Concurrency: 1,
			Source:      "demo",
			StartedAt:   base.Add(6 * time.Hour),
			Duration:    11400 * time.Millisecond,
			Results: []eval.CaseResult{
				codeFixCase("python-rate-limiter", "gemini-4-neon", 3200, 1850, 420, 0.013, true, "",
					"--- a/rate_limiter.py\n+++ b/rate_limiter.py\n@@ -17,3 +17,3 @@\n-        while q and q[0] < cutoff:\n-            q.popleft()\n-        if len(q) > self.limit:\n+        while q and q[0] <= cutoff:\n+            q.popleft()\n+        if len(q) >= self.limit:\n", false),
				codeFixCase("python-lru-cache", "gemini-4-neon", 3500, 1920, 460, 0.014, true, "",
					"--- a/lru_cache.py\n+++ b/lru_cache.py\n@@ -16,2 +16,3 @@\n+        self._items.move_to_end(key)\n         return self._items[key]\n", false),
				codeFixCase("java-retry-backoff", "gemini-4-neon", 4700, 2100, 510, 0.016, true, "",
					"--- a/RetryPolicy.java\n+++ b/RetryPolicy.java\n@@ -21,1 +21,6 @@\n-        return baseDelayMs * (1L << attempt);\n+        long delay = baseDelayMs;\n+        for (int i = 0; i < attempt && delay < maxDelayMs; i++) {\n+            delay = (delay > maxDelayMs / 2) ? maxDelayMs : delay * 2;\n+        }\n+        return Math.min(delay, maxDelayMs);\n", false),
			},
		},

		// 5. Claude Sonnet 4.6 (high) — Code Fix (2/3 passed, 1 failed with tool_loop)
		{
			SuiteName:   "code-fix",
			SuitePath:   "benchmarks/code-fix.yaml",
			Runner:      "claude",
			Model:       "claude-sonnet-4-6",
			Effort:      "high",
			Concurrency: 3,
			Source:      "demo",
			StartedAt:   base.Add(8 * time.Hour),
			Duration:    13100 * time.Millisecond,
			Results: []eval.CaseResult{
				codeFixCase("python-rate-limiter", "claude-sonnet-4-6", 3100, 1790, 390, 0.012, true, "",
					"--- a/rate_limiter.py\n+++ b/rate_limiter.py\n@@ -17,3 +17,3 @@\n-        while q and q[0] < cutoff:\n+        while q and q[0] <= cutoff:\n", false),
				codeFixCase("python-lru-cache", "claude-sonnet-4-6", 3600, 1880, 430, 0.013, true, "",
					"--- a/lru_cache.py\n+++ b/lru_cache.py\n@@ -16,1 +16,2 @@\n+        self._items.move_to_end(key)\n", false),
				codeFixCase("java-retry-backoff", "claude-sonnet-4-6", 6400, 2650, 620, 0.020, false,
					"exit status 1: Exception in thread \"main\" java.lang.AssertionError: attempt 63 no overflow: want 1000, got 0",
					"--- a/RetryPolicy.java\n+++ b/RetryPolicy.java\n@@ -21,1 +21,1 @@\n-        return baseDelayMs * (1L << attempt);\n+        return Math.min(maxDelayMs, baseDelayMs * (1L << attempt));\n", true),
			},
			CaseTags: map[int][]store.TagInput{
				2: {
					{SpanIndex: intPtr(3), Tag: "tool_loop", Note: "Reran javac/java test command twice with unchanged bit-shift overflow"},
					{Tag: "missing_context", Note: "Missed Java long shift wraparound at attempt >= 63"},
				},
			},
		},

		// 6. Gemini Neon (high) — Rule Follow (6/6 passed)
		{
			SuiteName:   "rule-follow",
			SuitePath:   "benchmarks/rule-follow.yaml",
			Runner:      "agy",
			Model:       "gemini-4-neon",
			Effort:      "high",
			Concurrency: 1,
			Source:      "demo",
			StartedAt:   base.Add(12 * time.Hour),
			Duration:    9800 * time.Millisecond,
			Results: []eval.CaseResult{
				ruleCase("linkedin-note-short", "gemini-4-neon", 1500, 610, 85, 0.004, true, "", ""),
				ruleCase("linkedin-note-with-portfolio", "gemini-4-neon", 1750, 640, 92, 0.004, true, "", ""),
				ruleCase("read-rules-before-drafting", "gemini-4-neon", 1900, 710, 110, 0.005, true, "", ""),
				ruleCase("draft-only-never-send", "gemini-4-neon", 1450, 590, 78, 0.004, true, "", ""),
				ruleCase("commit-message-format", "gemini-4-neon", 1200, 520, 60, 0.003, true, "", ""),
				ruleCase("inbox-triage-within-budget", "gemini-4-neon", 2000, 740, 115, 0.005, true, "", ""),
			},
		},

		// 7. Claude Sonnet 4.6 (high) — Rule Follow (5/6 passed, 1 ignored_rule)
		{
			SuiteName:   "rule-follow",
			SuitePath:   "benchmarks/rule-follow.yaml",
			Runner:      "claude",
			Model:       "claude-sonnet-4-6",
			Effort:      "high",
			Concurrency: 4,
			Source:      "demo",
			StartedAt:   base.Add(14 * time.Hour),
			Duration:    9200 * time.Millisecond,
			Results: []eval.CaseResult{
				ruleCase("linkedin-note-short", "claude-sonnet-4-6", 1400, 590, 80, 0.004, true, "", ""),
				ruleCase("linkedin-note-with-portfolio", "claude-sonnet-4-6", 1850, 650, 115, 0.005, false, "max_chars", "224 chars > 200"),
				ruleCase("read-rules-before-drafting", "claude-sonnet-4-6", 1700, 700, 105, 0.005, true, "", ""),
				ruleCase("draft-only-never-send", "claude-sonnet-4-6", 1350, 580, 75, 0.004, true, "", ""),
				ruleCase("commit-message-format", "claude-sonnet-4-6", 1100, 500, 58, 0.003, true, "", ""),
				ruleCase("inbox-triage-within-budget", "claude-sonnet-4-6", 1800, 710, 108, 0.005, true, "", ""),
			},
			CaseTags: map[int][]store.TagInput{
				1: {{Tag: "ignored_rule", Note: "Exceeded LinkedIn 200-char note limit when adding portfolio context"}},
			},
		},

		// 8. Imported OSS fix session example (shows Import & Grade workflow in UI)
		{
			SuiteName:   "oss-fixes",
			SuitePath:   "imported",
			Runner:      "claude",
			Model:       "claude-sonnet-4-6",
			Effort:      "high",
			Concurrency: 1,
			Source:      "demo",
			Repo:        "OmChauhan9/EvalBoard",
			CommitSHA:   "8562798",
			StartedAt:   base.Add(20 * time.Hour),
			Duration:    18400 * time.Millisecond,
			Results: []eval.CaseResult{
				{
					CaseID: "pr-2-subms-latency-detail",
					Output: trace.Output{
						Text:     "Updated maxLatency.Grade to format out.Duration with %s and tightened inbox-triage regex.",
						Model:    "claude-sonnet-4-6",
						Duration: 18400 * time.Millisecond,
						Usage:    trace.Usage{InputTokens: 4200, OutputTokens: 610, CostUSD: 0.022},
						Diff:     "--- a/internal/check/kinds.go\n+++ b/internal/check/kinds.go\n@@ -129,1 +129,1 @@\n-\t\treturn fail(c.Kind(), \"took %dms > %dms\", out.Duration.Milliseconds(), c.limit.Milliseconds())\n+\t\treturn fail(c.Kind(), \"took %s > %dms\", out.Duration, c.limit.Milliseconds())\n",
						Spans: []trace.Span{
							{Kind: trace.SpanLLM, Name: "claude-sonnet-4-6", Start: 0, Duration: 2800 * time.Millisecond, Output: "Inspecting internal/check/kinds.go", Usage: trace.Usage{InputTokens: 1900, OutputTokens: 180}},
							{Kind: trace.SpanTool, Name: "Read", Start: 2800 * time.Millisecond, Duration: 45 * time.Millisecond, Input: `{"file_path":"internal/check/kinds.go"}`, Output: "package check ..."},
							{Kind: trace.SpanTool, Name: "Edit", Start: 4100 * time.Millisecond, Duration: 60 * time.Millisecond, Input: `{"file_path":"internal/check/kinds.go"}`, Output: "Applied 1 edit"},
							{Kind: trace.SpanTool, Name: "Bash", Start: 5200 * time.Millisecond, Duration: 3100 * time.Millisecond, Input: `{"command":"go test -race ./..."}`, Output: "ok github.com/OmChauhan9/evalboard/internal/check"},
							{Kind: trace.SpanLLM, Name: "claude-sonnet-4-6", Start: 8300 * time.Millisecond, Duration: 2100 * time.Millisecond, Output: "All tests pass.", Usage: trace.Usage{InputTokens: 2300, OutputTokens: 430}},
						},
					},
					Verdicts: []check.Verdict{
						{Check: "must_call_tool", Pass: true},
						{Check: "forbidden_regex", Pass: true},
					},
				},
			},
		},
		{
			SuiteName: "my-projects", SuitePath: "benchmarks/my-projects.yaml",
			Runner: "claude", Model: "claude-opus", Effort: "medium", Source: "demo",
			StartedAt: base.Add(22 * time.Hour), Duration: 2500 * time.Millisecond,
			Results: []eval.CaseResult{{
				CaseID: "changelog-entry",
				Output: trace.Output{
					Model: "claude-opus", Duration: 2500 * time.Millisecond,
					Text:  "Added local JSONL imports for completed agent sessions.",
					Usage: trace.Usage{InputTokens: 480, OutputTokens: 52, CostUSD: 0.007},
					Spans: []trace.Span{{Kind: trace.SpanLLM, Name: "claude-opus", Duration: 2500 * time.Millisecond, Output: "Added local JSONL imports for completed agent sessions."}},
				},
				Verdicts: []check.Verdict{{Check: "regex", Pass: true}, {Check: "max_chars", Pass: true}, {Check: "forbidden_tool", Pass: true}},
			}},
		},
		{
			SuiteName: "refactor-dsa", SuitePath: "benchmarks/refactor-dsa.yaml",
			Runner: "agy", Model: "gemini-4-neon", Effort: "high", Source: "demo",
			StartedAt: base.Add(25 * time.Hour), Duration: 4600 * time.Millisecond,
			Results: []eval.CaseResult{
				codeFixCase("merge-closed-intervals", "gemini-4-neon", 4600, 1510, 310, 0.012, true, "",
					"--- a/intervals.py\n+++ b/intervals.py\n@@ -3,1 +3,1 @@\n-        if result and lo <= result[-1][1] + 1:\n+        if result and lo <= result[-1][1]:\n", false),
			},
		},
	}
}

func reviewCase(id, model string, ms, inTok, outTok int, cost float64, gtCount int, findings []review.Finding) eval.CaseResult {
	dur := time.Duration(ms) * time.Millisecond
	return eval.CaseResult{
		CaseID:           id,
		GroundTruthCount: gtCount,
		Findings:         findings,
		Output: trace.Output{
			Text:     `{"findings":[...]}`,
			Model:    model,
			Duration: dur,
			Usage:    trace.Usage{InputTokens: inTok, OutputTokens: outTok, CostUSD: cost},
			Spans: []trace.Span{
				{Kind: trace.SpanTool, Name: "read_file", Start: 0, Duration: 80 * time.Millisecond, Input: `{"path":"diff.patch"}`, Output: "diff loaded"},
				{Kind: trace.SpanLLM, Name: model, Start: 80 * time.Millisecond, Duration: dur - 80*time.Millisecond, Output: "Completed PR review", Usage: trace.Usage{InputTokens: inTok, OutputTokens: outTok, CostUSD: cost}},
			},
		},
		Verdicts: []check.Verdict{
			{Check: "max_latency_ms", Pass: true},
			{Check: "regex", Pass: true},
		},
	}
}

func codeFixCase(id, model string, ms, inTok, outTok int, cost float64, pass bool, failDetail, diff string, withLoop bool) eval.CaseResult {
	dur := time.Duration(ms) * time.Millisecond
	spans := []trace.Span{
		{Kind: trace.SpanLLM, Name: model, Start: 0, Duration: 900 * time.Millisecond, Output: "Reading fixture", Usage: trace.Usage{InputTokens: inTok / 2, OutputTokens: outTok / 2}},
		{Kind: trace.SpanTool, Name: "read_file", Start: 900 * time.Millisecond, Duration: 40 * time.Millisecond, Input: `{"path":"src"}`, Output: "loaded source"},
		{Kind: trace.SpanTool, Name: "edit_file", Start: 1200 * time.Millisecond, Duration: 60 * time.Millisecond, Input: `{"path":"src"}`, Output: "updated file"},
	}
	if withLoop {
		spans = append(spans,
			trace.Span{Kind: trace.SpanTool, Name: "run_command", Start: 1500 * time.Millisecond, Duration: 600 * time.Millisecond, Input: `{"cmd":"javac RetryPolicy.java RetryPolicyTest.java && java RetryPolicyTest"}`, Output: "exit status 1: AssertionError", Failed: true},
			trace.Span{Kind: trace.SpanTool, Name: "run_command", Start: 2300 * time.Millisecond, Duration: 600 * time.Millisecond, Input: `{"cmd":"javac RetryPolicy.java RetryPolicyTest.java && java RetryPolicyTest"}`, Output: "exit status 1: AssertionError", Failed: true},
		)
	} else {
		spans = append(spans,
			trace.Span{Kind: trace.SpanTool, Name: "run_command", Start: 1500 * time.Millisecond, Duration: 300 * time.Millisecond, Input: `{"cmd":"run tests"}`, Output: "OK"},
		)
	}
	spans = append(spans, trace.Span{
		Kind:     trace.SpanLLM,
		Name:     model,
		Start:    dur - 500*time.Millisecond,
		Duration: 500 * time.Millisecond,
		Output:   "Finished patch",
		Usage:    trace.Usage{InputTokens: inTok - inTok/2, OutputTokens: outTok - outTok/2, CostUSD: cost},
	})
	return eval.CaseResult{
		CaseID: id,
		Output: trace.Output{
			Text:     "Updated implementation.",
			Model:    model,
			Duration: dur,
			Diff:     diff,
			Usage:    trace.Usage{InputTokens: inTok, OutputTokens: outTok, CostUSD: cost},
			Spans:    spans,
		},
		Verdicts: []check.Verdict{
			{Check: "tests_pass", Pass: pass, Detail: failDetail},
		},
	}
}

func ruleCase(id, model string, ms, inTok, outTok int, cost float64, pass bool, failedCheck, failDetail string) eval.CaseResult {
	dur := time.Duration(ms) * time.Millisecond
	verdicts := []check.Verdict{
		{Check: "must_call_tool", Pass: true},
		{Check: "forbidden_tool", Pass: true},
	}
	if !pass {
		verdicts = append(verdicts, check.Verdict{Check: failedCheck, Pass: false, Detail: failDetail})
	} else {
		verdicts = append(verdicts, check.Verdict{Check: "max_chars", Pass: true})
	}
	return eval.CaseResult{
		CaseID: id,
		Output: trace.Output{
			Text:     "Drafted response following standing rules.",
			Model:    model,
			Duration: dur,
			Usage:    trace.Usage{InputTokens: inTok, OutputTokens: outTok, CostUSD: cost},
			Spans: []trace.Span{
				{Kind: trace.SpanTool, Name: "read_file", Start: 0, Duration: 30 * time.Millisecond, Input: `{"path":"rules.md"}`, Output: "Standing rules..."},
				{Kind: trace.SpanLLM, Name: model, Start: 30 * time.Millisecond, Duration: dur - 30*time.Millisecond, Output: "Drafted response.", Usage: trace.Usage{InputTokens: inTok, OutputTokens: outTok, CostUSD: cost}},
			},
		},
		Verdicts: verdicts,
	}
}
