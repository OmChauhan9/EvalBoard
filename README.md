# evalboard

evalboard is a local-first eval runner, transcript importer, and trace debugger for AI agents, in the spirit of JUnit plus a DevTools profiler. You describe cases in YAML (a prompt, optional sandbox fixtures, optional code-review ground truth, and deterministic rules), either **import completed local agent sessions** (ToS-safe primary workflow) or run suites inside isolated temp sandboxes, persist spans/tokens/diffs/findings in SQLite, and stream live run progress over HTTP + SSE.

## Run it

### 1. Start the local API + SSE server in Demo Mode (zero setup, $0)

```sh
go run ./cmd/evalboard serve --demo
```

Then inspect Standings, the Code Review rubric board, Error Analysis, or stream a live benchmark run via `curl`:

```sh
# Level 1 standings across all benchmarks
curl -s http://127.0.0.1:8080/api/standings | jq

# Level 2 per-benchmark view (Code Review: Findings, Valid/Plausible/Wrong, Recall, Wrong%)
curl -s http://127.0.0.1:8080/api/benchmarks/code-review | jq

# Trigger an async mock run and watch live progress over SSE
JOB_ID=$(curl -s -X POST http://127.0.0.1:8080/api/runs \
  -H 'Content-Type: application/json' \
  -d '{"suite":"code-review","runner":"mock","concurrency":2}' | jq -r .job_id)
curl -N "http://127.0.0.1:8080/api/jobs/${JOB_ID}/events"
```

### 2. Import & Grade completed local sessions (ToS-safe primary workflow)

Import completed Claude Code (`~/.claude/projects/*/*.jsonl`), Antigravity/T3 (`transcript.jsonl`), or `stream-json` NDJSON transcripts into SQLite and grade deterministic checks + trace health (`failed_tool_calls`, `retry_loops`) with zero automated consumer-OAuth loops:

```sh
go run ./cmd/evalboard import /path/to/session.jsonl \
  --suite benchmarks/code-review.yaml \
  --case pr-go-sql-handler \
  --repo my-repo
```

You can also discover recent local sessions via `GET /api/sessions` and import them with `POST /api/import`.

### 3. Run benchmark suites from the CLI

```sh
# Rule Follow (includes tool_order check)
go run ./cmd/evalboard run benchmarks/rule-follow.yaml --runner mock --concurrency 4

# Code Fix (runs real Python unittest & Java tests inside temp sandboxes)
go run ./cmd/evalboard run benchmarks/code-fix.yaml --runner mock --concurrency 3

# Code Review (scores Valid / Plausible / Wrong, Recall, Wrong%)
go run ./cmd/evalboard run benchmarks/code-review.yaml --runner mock --concurrency 2

# Inspect stored runs
go run ./cmd/evalboard runs list
go run ./cmd/evalboard runs show 1
```

Run against live CLIs (see [Runner safety & ToS guardrails](#sandboxing--safety)):

```sh
# Claude CLI with a Commercial API key (parallel runs allowed)
ANTHROPIC_API_KEY=... go run ./cmd/evalboard run benchmarks/code-fix.yaml --runner claude --concurrency 3 --timeout 3m

# Antigravity CLI for personal, single-user sequential runs
go run ./cmd/evalboard run benchmarks/code-fix.yaml --runner agy --model gemini-4-neon --effort high --concurrency 1
```

## HTTP API endpoints (`evalboard serve`)

| Method & Path | Purpose |
| --- | --- |
| `GET /api/health` | Liveness check |
| `GET /api/standings` | Level 1 multi-benchmark leaderboard across `(runner, model, effort)` variants |
| `GET /api/benchmarks` | List available YAML suites and recorded run counts |
| `GET /api/benchmarks/{name}` | Level 2 per-benchmark variant table, ground-truth rubric, and recent runs |
| `GET /api/runs` | List runs (filterable by `suite`, `runner`, `model`, `effort`, `source`, `limit`) |
| `POST /api/runs` | Launch an async benchmark run (enforces ToS guardrails), returns `{job_id, stream_url}` |
| `GET /api/runs/{id}` | Level 3 run drilldown: cases, spans waterfall, verdicts, diffs, trace health, findings, tags |
| `GET /api/jobs/{id}/events` | SSE (`text/event-stream`) live run progress with replay of prior events |
| `GET /api/sessions` | Discover recent local Claude Code and Antigravity `.jsonl` transcripts |
| `POST /api/import` | Import a discovered transcript path or uploaded JSONL content and grade it |
| `PATCH /api/findings/{id}` | Label a review finding (`valid` / `plausible` / `wrong` / `unreviewed`) + optional `ground_truth_id` |
| `POST /api/cases/{id}/findings` | Add a review finding manually to a stored case |
| `POST /api/cases/{id}/tags` | Attach a failure-mode tag (`missing_context`, `tool_loop`, `hallucinated_api`, `ignored_rule`) to a case or span |
| `DELETE /api/tags/{id}` | Remove a failure-mode tag |
| `GET /api/error-analysis` | Aggregated failure-mode tag counts and trace-health totals |
| `POST /api/demo/seed` | Idempotently seed realistic multi-model demo runs |

## Sandboxing & safety

Each live/mock run executes inside a fresh temporary directory created under the OS temp folder (with any `sandbox:` fixture files copied into it, rejecting symlinks), so repository files are never mutated. Both CLI adapters run non-interactively without bypassing permissions (`claude` uses `--permission-mode acceptEdits --permission-prompts none`; `agy` uses `--mode accept-edits --sandbox`).

**Runner ToS guardrails (enforced by both CLI and HTTP API):**
- **`import`** (`evalboard import` / `POST /api/import`) is the primary ToS-safe workflow for grading real consumer sessions—zero live headless loops.
- **`mock`** is the safe default for offline and automated CI/benchmark runs.
- **`claude`** requires `ANTHROPIC_API_KEY` (Commercial API) for automated or parallel runs. Without `ANTHROPIC_API_KEY`, `evalboard` refuses to launch `claude` unless `--allow-cli-runner` is explicitly passed with `--concurrency 1`.
- **`agy`** is restricted to personal, single-user sequential runs (`--concurrency 1`, requiring `--allow-cli-runner` to override).

## Suite format

```yaml
name: code-review
description: Review buggy PR diffs with a curated ground-truth bug list.
cases:
  - id: pr-go-sql-handler
    prompt: Review this Go HTTP handler diff...
    ground_truth:
      - id: sql-injection
        title: SQL injection via string concatenation
        severity: high
    checks:
      max_latency_ms: 15000
      regex: '"findings"\s*:'
```

### Checks

| Key | Value | Passes when |
| --- | --- | --- |
| `max_chars` | non-negative integer | output text has at most this many Unicode code points |
| `must_call_tool` | string or list of strings | agent called every listed tool |
| `forbidden_tool` | string or list of strings | agent called none of the listed tools |
| `tool_order` | list of 2+ unique strings | every listed tool was called, with first calls in the listed order |
| `regex` | string or list of strings | output text matches every pattern ([Go RE2 syntax](https://pkg.go.dev/regexp/syntax)) |
| `forbidden_regex` | string or list of strings | output text matches none of the patterns ([Go RE2 syntax](https://pkg.go.dev/regexp/syntax)) |
| `max_latency_ms` | non-negative integer | whole run took at most this many milliseconds |
| `tests_pass` | command string or `{cmd, timeout_ms}` | command exits `0` when run inside the case's sandbox directory |

## Layout

```
cmd/evalboard       CLI (`run`, `import`, `serve`, `seed`, `runs list`, `runs show`)
internal/bench      suite loading and validation (checks, sandboxes, ground-truth rubrics)
internal/check      deterministic checks (`max_chars`, `tool_order`, `tests_pass`, ...)
internal/review     Theo-style review scoring (`Valid`/`Plausible`/`Wrong`, `Recall`, `Wrong%`)
internal/runner     Runner interface, ToS guardrails, mock runner, and `claude` / `agy` CLI adapters
internal/importer   local session discovery and JSONL transcript parser (Claude & Antigravity)
internal/sandbox    isolated temp workspace creation and diff capture
internal/eval       bounded worker-pool evaluator with live progress events
internal/store      SQLite persistence (runs, cases, spans, verdicts, findings, tags, standings)
internal/demo       idempotent multi-model demo seed data
internal/server     stdlib net/http JSON API and SSE live streaming hub
internal/trace      Output, Span, Usage, and trace Health types
benchmarks/         example suites (`rule-follow.yaml`, `code-fix.yaml`, `code-review.yaml`) and fixtures
```
