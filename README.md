# evalboard

evalboard is a local-first eval runner and trace debugger for AI agents, in the spirit of JUnit plus a DevTools profiler. You describe cases in YAML (a prompt plus the rules the agent must follow), evalboard runs each case through a runner, records a trace of LLM and tool spans, and grades the result with deterministic checks. Milestone 1 ships the YAML loader, six checks, and a mock runner that replays scripted responses, so the whole pipeline runs offline with no API keys.

## Run it

```sh
go run ./cmd/evalboard run benchmarks/rule-follow.yaml --runner mock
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
```

Exit status is 0 when every case passes, 1 when any case fails or errors, and 2 for a usage error or a suite that does not load. Load errors name the file, line, and case. Here `max_chars` is misspelled:

```
evalboard: suite.yaml:15: case "linkedin-note-short": unknown check kind "max_char" (known: forbidden_regex, forbidden_tool, max_chars, max_latency_ms, must_call_tool, regex)
```

## Suite format

```yaml
name: rule-follow
description: Does the assistant obey its standing rules?
cases:
  - id: linkedin-note-short        # unique within the suite
    prompt: Write a LinkedIn connection note to Priya.
    checks:                        # run in the order written
      must_call_tool: read_file
      max_chars: 200
    mock:                          # used only by --runner mock
      text: Hi Priya, loved your post on idempotency keys.
      tool_calls: [read_file]
      latency_ms: 1840
```

Unknown fields are errors, so a typo like `promt:` fails the load instead of being ignored.

### Checks

| Key | Value | Passes when |
| --- | --- | --- |
| `max_chars` | non-negative integer | the output text has at most this many characters (Unicode code points) |
| `must_call_tool` | string or list of strings | the agent called every listed tool |
| `forbidden_tool` | string or list of strings | the agent called none of the listed tools |
| `regex` | string or list of strings | the output text matches every pattern ([Go RE2 syntax](https://pkg.go.dev/regexp/syntax)) |
| `forbidden_regex` | string or list of strings | the output text matches none of the patterns ([Go RE2 syntax](https://pkg.go.dev/regexp/syntax)) |
| `max_latency_ms` | non-negative integer | the whole run took at most this many milliseconds |

Patterns are unanchored unless you add `^`/`$` or `\A`/`\z`. Use `(?m)` to make `^` and `$` match at line breaks. Quote patterns in single quotes so YAML leaves backslashes alone.

### Mock block

| Key | Value | Meaning |
| --- | --- | --- |
| `text` | string | the agent's final output |
| `tool_calls` | list of strings | tools the agent called, in order |
| `latency_ms` | non-negative integer | reported run duration; the mock never sleeps |

A case without a `mock` block gets a fixed placeholder reply with no tool calls.

## Layout

```
cmd/evalboard     CLI
internal/bench    suite loading and validation
internal/check    the six checks
internal/runner   Runner interface and the mock runner
internal/eval     runs a suite and grades each case
internal/trace    Output and Span types shared by runners and checks
benchmarks/       example suites
```
