# evalboard

evalboard is a local-first eval runner and trace debugger for AI agents, in the spirit of JUnit plus a DevTools profiler. You describe cases in YAML (a prompt, optional sandbox fixtures, and the rules the agent must follow), evalboard runs each case in an isolated temporary sandbox using your locally authenticated CLIs or a deterministic mock runner, records spans/tokens/diffs to SQLite, and grades every case deterministically.

## Run it

Run the starter rule-following suite offline with the mock runner:

```sh
go run ./cmd/evalboard run benchmarks/rule-follow.yaml --runner mock --concurrency 4
```

```
CASE                          STATUS  TIME   DETAILS
linkedin-note-short           PASS    1.84s
linkedin-note-with-portfolio  FAIL    2.21s  max_chars: 242 chars > 200
read-rules-before-drafting    PASS    2.65s
draft-only-never-send         FAIL    1.32s  forbidden_tool: called send_message
commit-message-format         PASS    960ms
inbox-triage-within-budget    PASS    2.38s

4/6 passed · 2 failed · 0 errored
saved run #1 to data/evalboard.db
```

Run the sandboxed **Code Fix** suite (runs real Python `unittest` and Java tests inside temporary sandboxes):

```sh
go run ./cmd/evalboard run benchmarks/code-fix.yaml --runner mock --concurrency 3
```

Run against live CLIs (see [Runner safety & ToS guardrails](#sandboxing--safety)):

```sh
# Claude CLI with a Commercial API key (parallel runs allowed)
ANTHROPIC_API_KEY=... go run ./cmd/evalboard run benchmarks/code-fix.yaml --runner claude --concurrency 3 --timeout 3m

# Antigravity CLI for personal, single-user sequential runs
go run ./cmd/evalboard run benchmarks/code-fix.yaml --runner agy --model gemini-4-neon --effort high --concurrency 1
```

Inspect past runs stored in SQLite (`data/evalboard.db`):

```sh
go run ./cmd/evalboard runs list
go run ./cmd/evalboard runs show 1
```

### CLI flags (`evalboard run`)

| Flag | Default | Meaning |
| --- | --- | --- |
| `--runner` | `mock` | Runner adapter: `mock`, `claude`, or `agy` |
| `--model` | `""` | Optional model override passed to CLI runners |
| `--effort` | `""` | Optional reasoning effort passed to CLI runners |
| `--concurrency` | `1` | Max cases executed in parallel via bounded worker pool |
| `--timeout` | `0` | Optional per-case timeout (e.g. `2m`, `90s`) |
| `--db` | `data/evalboard.db` | SQLite database path (`--db ""` skips saving) |
| `--keep-sandbox` | `false` | Preserve failed/errored temp sandboxes on disk for inspection |
| `--allow-cli-runner` | `false` | Explicit opt-in for non-API-key sequential `claude` runs or parallel `agy` runs |

Exit status is `0` when every case passes, `1` when any case fails or errors, and `2` for a usage, suite load, or storage error. Load errors name the file, line, and case:

```
evalboard: suite.yaml:15: case "linkedin-note-short": unknown check kind "max_char" (known: forbidden_regex, forbidden_tool, max_chars, max_latency_ms, must_call_tool, regex, tests_pass, tool_order)
```

## Sandboxing & safety

Each case executes inside a fresh temporary directory created under the OS temp folder (with any `sandbox:` fixture files copied into it), so your repository files are never mutated. Both CLI adapters run non-interactively without bypassing permissions (`claude` uses `--permission-mode acceptEdits --permission-prompts none`; `agy` uses `--mode accept-edits --sandbox`). In v1/Milestone 2, the temp folder isolates files rather than providing full OS containerization.

**Runner ToS guardrails:**
- **`mock`** is the safe default for offline and automated CI/benchmark runs.
- **`claude`** requires `ANTHROPIC_API_KEY` (Commercial API) for automated or parallel runs. Without `ANTHROPIC_API_KEY`, `evalboard` refuses to launch `claude` unless you explicitly pass `--allow-cli-runner` with `--concurrency 1`, preventing accidental parallel headless loops against consumer OAuth logins.
- **`agy`** is intended for personal, user-initiated single-user runs and defaults to sequential execution (`--concurrency 1`, requiring `--allow-cli-runner` to override).
- Upcoming Milestone 3 adds **Import & Grade** mode so you can grade completed local session transcripts with zero live automation against consumer subscriptions.

## Suite format

```yaml
name: code-fix
description: Fix buggy modules inside isolated sandboxes.
cases:
  - id: python-rate-limiter         # unique within the suite
    sandbox: fixtures/code-fix/python-rate-limiter  # optional fixture dir relative to suite
    prompt: Fix rate_limiter.py so `python3 -m unittest -v` passes.
    checks:                         # run in the order written
      tests_pass: "python3 -m unittest -v"
    mock:                           # used only by --runner mock
      text: Fixed boundary expiry and quota check.
      tool_calls: [read_file, edit_file, run_command]
      latency_ms: 1450
      input_tokens: 680
      output_tokens: 190
      cost_usd: 0.004
      files:                        # optional files written into the sandbox by --runner mock
        rate_limiter.py: |
          ...
```

Unknown fields are errors, so a typo like `promt:` fails the load instead of being ignored.

### Checks

| Key | Value | Passes when |
| --- | --- | --- |
| `max_chars` | non-negative integer | the output text has at most this many characters (Unicode code points) |
| `must_call_tool` | string or list of strings | the agent called every listed tool |
| `forbidden_tool` | string or list of strings | the agent called none of the listed tools |
| `tool_order` | list of 2+ unique strings | every listed tool was called, with first calls in the listed order |
| `regex` | string or list of strings | the output text matches every pattern ([Go RE2 syntax](https://pkg.go.dev/regexp/syntax)) |
| `forbidden_regex` | string or list of strings | the output text matches none of the patterns ([Go RE2 syntax](https://pkg.go.dev/regexp/syntax)) |
| `max_latency_ms` | non-negative integer | the whole run took at most this many milliseconds |
| `tests_pass` | command string or `{cmd, timeout_ms}` | the command exits `0` when run inside the case's sandbox directory |

Patterns are unanchored unless you add `^`/`$` or `\A`/`\z`. Use `(?m)` to make `^` and `$` match at line breaks. Quote patterns in single quotes so YAML leaves backslashes alone.

### Mock block

| Key | Value | Meaning |
| --- | --- | --- |
| `text` | string | the agent's final output |
| `tool_calls` | list of strings | tools the agent called, in order |
| `latency_ms` | non-negative integer | reported run duration; the mock never sleeps |
| `files` | map of relative path → content | files written into the temp sandbox before checks run |
| `input_tokens`, `output_tokens` | non-negative integer | reported token counts stored in SQLite |
| `cost_usd` | non-negative number | reported cost stored in SQLite |

A case without a `mock` block gets a fixed placeholder reply with no tool calls.

## Layout

```
cmd/evalboard       CLI (`run`, `runs list`, `runs show`)
internal/bench      suite loading and validation
internal/check      deterministic checks (`max_chars`, `tool_order`, `tests_pass`, ...)
internal/runner     Runner interface, mock runner, and `claude` / `agy` CLI adapters
internal/sandbox    isolated temp workspace creation and diff capture
internal/eval       bounded worker-pool evaluator
internal/store      SQLite persistence for runs, cases, spans, and verdicts
internal/trace      Output, Span, and Usage types shared across packages
benchmarks/         example suites (`rule-follow.yaml`, `code-fix.yaml`) and fixtures
```
