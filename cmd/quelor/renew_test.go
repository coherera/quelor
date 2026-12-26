package main

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestDecideRenew(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const later, earlier = "2026-12-25T15:00:00+01:00", "2026-12-25T11:59:59Z"
	const at = "2026-12-25T14:00:00Z"
	cases := []struct {
		name, remaining, reset string
		exit                   int
		line                   string
	}{
		{"plenty", "0.4", later, 0, "admit model_credits remaining=0.4 threshold=0.15 reset=" + at},
		{"at the threshold", "0.15", later, 0, "admit model_credits remaining=0.15 threshold=0.15 reset=" + at},
		{"below", "0.14", later, 45, "defer model_credits remaining=0.14 threshold=0.15 reset=" + at},
		{"nothing left, no reset", "0", "", 45, "defer model_credits remaining=0 threshold=0.15 reset="},
		{"plenty, no reset", "0.4", "", 43, "degraded model_credits remaining=0.4 threshold=0.15 reset="},
		{"no reading", "", later, 43, "degraded model_credits remaining= threshold=0.15 reset=" + at},
		{"percent", "40", later, 43, "degraded model_credits remaining= threshold=0.15 reset=" + at},
		{"negative", "-0.1", later, 43, "degraded model_credits remaining= threshold=0.15 reset=" + at},
		{"NaN", "NaN", later, 43, "degraded model_credits remaining= threshold=0.15 reset=" + at},
		{"stale", "0.4", earlier, 43, "degraded model_credits remaining= threshold=0.15 reset=" + earlier},
		{"bad reset", "0.4", "soon", 43, "degraded model_credits remaining= threshold=0.15 reset="},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decideRenew("model_credits", tc.remaining, tc.reset, 0.15, now)
			if got.Exit != tc.exit || got.line() != tc.line {
				t.Fatalf("exit %d, line %q; want %d, %q", got.Exit, got.line(), tc.exit, tc.line)
			}
		})
	}
}

func TestRenewCommand(t *testing.T) {
	reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	args := []string{"renew", "--resource", "model_credits", "--remaining", "0.2", "--reset", reset.Format(time.RFC3339), "--json"}
	if code, _, stderr := execCLI(t, args, "", nil); code != 0 {
		t.Fatalf("default threshold: exit %d stderr %q", code, stderr)
	}
	for name, unknown := range map[string][]string{
		"no reading": {"renew", "--resource", "model_credits", "--reset", reset.Format(time.RFC3339)},
		"no reset":   {"renew", "--resource", "model_credits", "--remaining", "0.9"},
	} {
		if code, stdout, stderr := execCLI(t, unknown, "", nil); code != 43 || !strings.HasPrefix(stdout, "degraded ") {
			t.Fatalf("%s: exit %d stdout %q stderr %q", name, code, stdout, stderr)
		}
	}
	code, stdout, stderr := execCLI(t, append(args, "--threshold", "0.25"), "", nil)
	if code != 45 {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
	var got renewResult
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got.Verdict != "defer" || got.Exit != 45 || got.Remaining == nil || *got.Remaining != 0.2 || got.Reset == nil || !got.Reset.Equal(reset) {
		t.Fatalf("%+v", got)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestRenewWriteError(t *testing.T) {
	args := []string{"--resource", "model_credits", "--remaining", "0"}
	for _, extra := range [][]string{nil, {"--json"}} {
		if code := runRenew(append(args, extra...), failingWriter{}, io.Discard); code != exitIO {
			t.Fatalf("%v: exit %d, want %d", extra, code, exitIO)
		}
	}
}
