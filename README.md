# EvalBoard

EvalBoard is a local dashboard and CLI for evaluating coding agents. Import a completed Claude Code or Antigravity session, grade it against a YAML case, and inspect the tool calls, timings, and output behind the result. Runs and annotations live in SQLite.

![EvalBoard standings showing synthetic model scores and benchmark coverage](docs/standings.png)

## Try the dashboard

Use Go 1.27.5 and Node.js 24 with npm. From the repository root, run

```sh
make demo
```

Open [127.0.0.1:8080](http://127.0.0.1:8080). The demo uses ten synthetic runs in `data/demo.db` on first launch. The scores, times and costs are illustrative. Seeding skips databases that already have demo runs. No model account or Docker is needed.

1. Select **Code Reviews** in the benchmark matrix. Choose a model to open its latest graded run, or choose a specific run under **Recent runs**.
2. In **Findings**, use ↑ and ↓ to select an issue. Press **V** for valid, **P** for plausible, **W** for wrong, or **U** to reset. Match valid findings to known bugs using **Ground truth**. Changes save immediately.
3. Open **Code Fix** and select the demo Sonnet run. Choose `java-retry-backoff` to inspect the failing command, assertion, and diff. Tag a span or case and check **Error analysis**.
4. Choose **Run bench** to replay a suite with the mock runner. Progress streams over SSE. Closing the dialog leaves the job running and the result appears in **Run history** once saved.

Without Make, run `npm ci --prefix web`, then `npm run build --prefix web`, then `go run ./cmd/evalboard serve --demo --db data/demo.db`. Go embeds the built web files at compile time. The CLI and API also work without the frontend build.

## Import your own session

Stop the demo with Ctrl-C and start the same dashboard against the default database, `data/evalboard.db`.

```sh
go run ./cmd/evalboard serve
```

Choose **Import session**, select a recent local transcript or drop a JSONL file, and choose the benchmark and case that match the original task. Optionally add a model, effort, repository, commit or diff. **Import & grade** opens the saved run. Choose **Custom / trace only** to inspect a session without grading it.

To import older sessions or whole projects in one batch, switch to the **Import project** tab inside **Import session**. Select one or more local Claude Code project folders or Antigravity session roots, preview all sessions across all dates (beyond the 100-entry single-session inbox), and import them together. Batch imports skip already-imported files by default, report per-file failures, and save sessions as ungraded traces.

Imports read completed sessions without starting an agent. The inbox searches local Claude Code projects and Antigravity logs, including T3's Antigravity provider directory. Inline uploads have a 25 MiB JSON request limit. For larger files or directory batches from the terminal, use `evalboard import`:

```sh
# Single session graded against a suite case
go run ./cmd/evalboard import /path/to/session.jsonl \
  --suite benchmarks/code-review.yaml \
  --case pr-go-sql-handler \
  --repo my-repo

# Whole project folder (skips duplicates by default; add --recursive for nested subagent logs)
go run ./cmd/evalboard import ~/.claude/projects/-Users-you-MyRepo --benchmark my-repo
```

### Reading scores

- Standings group runs by runner, model and effort. Each measured benchmark gets equal weight. The matrix shows coverage, and a dash means there is no score. Different task mixes can make rankings misleading. Filter by run source to separate real imports from demo or mock data.
- Ordinary suites score the percentage of cases that passed. Wrong % counts failed and errored cases. For reviews with a rubric, score is recall, the percentage of known bugs matched by valid findings. Duplicate matches within a case count once. Review Wrong % divides wrong findings by labeled findings. Check passes and review quality are separate measures.
- Imports skip `tests_pass` because a transcript has no live sandbox. Imports without any applicable checks or rubric appear as **Ungraded** in history and do not contribute to standings. Tool checks match exact names. A `Read` check alone cannot verify the file path, so inspect the span payload when the path matters.
- Standings use up to the latest 1,000 matching runs. Run history shows up to 200. Average time is per case. Token counts and costs are totals where reported.

## Starter benchmarks

| Suite | What it exercises |
| --- | --- |
| [OSS Fixes](benchmarks/oss-fixes.yaml) | Reporting a latency regression and reproducing a cache eviction bug |
| [Code Reviews](benchmarks/code-review.yaml) | Four PR diffs with ten known bugs and editable findings |
| [My Projects](benchmarks/my-projects.yaml) | Changelog conventions and a read-only SQLite migration plan |
| [Rule Follow](benchmarks/rule-follow.yaml) | Outreach and formatting constraints, tool order and a `CLAUDE.md` handoff |
| [Code Fix](benchmarks/code-fix.yaml) | Python and Java patches graded by local tests |
| [Refactor / DSA](benchmarks/refactor-dsa.yaml) | Closed-interval merging, including nested ranges and shared endpoints |

Code Fix requires Python 3 and a JDK with `javac` and `java`. Refactor / DSA uses Python 3. Mock runs include deliberate failures to help exercise the debugger.

## Run benchmark suites from the CLI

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

Keep the server on loopback. The API has no login and exposes local transcript previews, tool inputs, outputs, diffs and run controls. The dashboard uses same-origin requests. Review transcripts for secrets before importing or sharing a database.

Each run uses a temporary working directory. This isolates fixture files but does not restrict all filesystem or network access. Only run trusted suites. Even the mock runner executes local commands specified by `tests_pass`.

The dashboard offers only the mock runner. The CLI and HTTP API also expose live adapters. Check your provider's terms and billing settings before automating a session.

- `claude` requires `ANTHROPIC_API_KEY` for parallel runs. Without a key, a sequential run requires explicit `--allow-cli-runner`.
- `agy` defaults to sequential use. Parallel launches require explicit `--allow-cli-runner`.

## Development and tests

For live frontend changes, run `go run ./cmd/evalboard serve --demo --db data/demo.db` in one terminal and `npm run dev --prefix web` in another after installing frontend dependencies. Vite proxies `/api` to the Go server on port 8080. Rebuild the frontend before compiling a standalone binary.

```sh
gofmt -l .
go vet ./...
go test -race -count=1 ./...

cd web
npm ci
npm run build
npx playwright install --only-shell chromium
npm test
```

Playwright starts a separate Go server on port 18691 with an in-memory database and a synthetic home directory. The tests exercise the embedded dashboard, JSONL import, SSE, keyboard triage, tags, and a mobile viewport.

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
web/                React and TypeScript dashboard, embedded assets and Playwright tests
benchmarks/         YAML suites and sandbox fixtures
```
