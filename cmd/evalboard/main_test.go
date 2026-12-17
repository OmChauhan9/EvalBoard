package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunRuleFollowSuite(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "../../benchmarks/rule-follow.yaml", "--runner", "mock"}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("exit code %d, want 1 (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "4/6 passed · 2 failed · 0 errored") {
		t.Errorf("summary line missing from output:\n%s", stdout.String())
	}
}

func TestRunMissingFile(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "nope.yaml", "--runner", "mock"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "nope.yaml") {
		t.Errorf("stderr does not name the missing file: %q", stderr.String())
	}
}

func TestRunUsageErrors(t *testing.T) {
	tests := [][]string{
		{},
		{"bogus"},
		{"run"},
		{"run", "a.yaml", "b.yaml"},
		{"run", "../../benchmarks/rule-follow.yaml", "--runner", "nope"},
		{"run", "--bad-flag", "a.yaml"},
	}
	for _, args := range tests {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("run(%q) exit code %d, want 2", args, code)
		}
	}
}

func TestHelpExitsZero(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-h"}, &stdout, &stderr); code != 0 {
		t.Errorf("exit code %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "usage:") {
		t.Errorf("-h did not print usage: %q", stdout.String())
	}
}
