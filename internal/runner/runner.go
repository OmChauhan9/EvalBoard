// Package runner executes a benchmark case against an agent and records a
// trace of what it did.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

const (
	maxStdoutBytes = 16 << 20
	maxStderrBytes = 1 << 20
)

// Config holds optional settings shared across runner adapters.
type Config struct {
	Model  string
	Effort string
}

// Runner sends one case's prompt to an agent inside workDir and returns what
// it observed. An error means the run itself failed, not that the output was
// wrong.
type Runner interface {
	Name() string
	Run(ctx context.Context, c bench.Case, workDir string) (trace.Output, error)
}

var factories = map[string]func(Config) Runner{
	"mock": func(Config) Runner { return Mock{} },
	"claude": func(cfg Config) Runner {
		return &Claude{Binary: "claude", Model: cfg.Model, Effort: cfg.Effort}
	},
	"agy": func(cfg Config) Runner {
		return &Agy{Binary: "agy", Model: cfg.Model, Effort: cfg.Effort}
	},
}

// New builds the runner registered under name with optional config.
func New(name string, cfg Config) (Runner, error) {
	makeRunner, ok := factories[name]
	if !ok {
		known := slices.Sorted(maps.Keys(factories))
		return nil, fmt.Errorf("unknown runner %q (known: %s)", name, strings.Join(known, ", "))
	}
	return makeRunner(cfg), nil
}

// Lookup returns the runner registered under name using default config.
func Lookup(name string) (Runner, error) {
	return New(name, Config{})
}

// CheckGuardrail enforces ToS safety rules before launching live CLI runners.
// mock is always allowed; claude requires ANTHROPIC_API_KEY (Commercial API)
// for automated or parallel runs unless allowCLI opts into sequential runs;
// agy defaults to single-user sequential runs unless allowCLI overrides it.
func CheckGuardrail(runnerName string, concurrency int, allowCLI bool, getenv func(string) string) error {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	switch runnerName {
	case "claude":
		if strings.TrimSpace(getenv("ANTHROPIC_API_KEY")) == "" {
			if !allowCLI {
				return errors.New("refusing --runner claude without ANTHROPIC_API_KEY: automated headless runs on consumer OAuth logins risk ToS enforcement; set ANTHROPIC_API_KEY, pass --allow-cli-runner with --concurrency 1 to opt in, or use --runner mock")
			}
			if concurrency > 1 {
				return fmt.Errorf("refusing --runner claude with --concurrency %d without ANTHROPIC_API_KEY: parallel headless runs require a Commercial API key (use --concurrency 1 with --allow-cli-runner, or set ANTHROPIC_API_KEY)", concurrency)
			}
		}
	case "agy":
		if concurrency > 1 && !allowCLI {
			return fmt.Errorf("refusing --runner agy with --concurrency %d: agy runs are limited to single-user sequential execution (--concurrency 1) unless --allow-cli-runner is explicitly passed", concurrency)
		}
	}
	return nil
}

type cliResult struct {
	stdout   []byte
	stderr   string
	duration time.Duration
	err      error
}

// runCLI launches a CLI subprocess in workDir with stdin closed so headless
// runs never block on interactive prompts, and kills the full process group if
// ctx is canceled.
func runCLI(ctx context.Context, workDir, bin string, args []string) cliResult {
	start := time.Now()
	cmd := exec.CommandContext(ctx, bin, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	stdout := &cappedBuffer{max: maxStdoutBytes}
	stderr := &cappedBuffer{max: maxStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	return cliResult{
		stdout:   stdout.Bytes(),
		stderr:   strings.TrimSpace(stderr.String()),
		duration: time.Since(start),
		err:      err,
	}
}

func formatCLIError(bin string, res cliResult) error {
	if errors.Is(res.err, exec.ErrNotFound) {
		return fmt.Errorf("%s CLI not found on PATH", bin)
	}
	if res.stderr != "" {
		msg := firstNonEmptyLines(res.stderr, 3)
		return fmt.Errorf("%s failed (%v): %s", bin, res.err, msg)
	}
	return fmt.Errorf("%s failed: %w", bin, res.err)
}

func firstNonEmptyLines(s string, maxLines int) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
			if len(out) == maxLines {
				break
			}
		}
	}
	joined := strings.Join(out, " | ")
	if len(joined) > 280 {
		return joined[:277] + "..."
	}
	return joined
}

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.max - c.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			c.buf.Write(p[:rem])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) Bytes() []byte  { return c.buf.Bytes() }
func (c *cappedBuffer) String() string { return c.buf.String() }
