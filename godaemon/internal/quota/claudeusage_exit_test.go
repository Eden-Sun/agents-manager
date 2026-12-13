package quota

import (
	"strings"
	"testing"
	"time"
)

func TestAClaudeUsageProbeThatExitsOneIsNotAQuotaReading(t *testing.T) {
	t.Parallel()
	out := "\nAM_AUTH_BEGIN\n{\"loggedIn\":true,\"authMethod\":\"claude.ai\"}\n\nAM_AUTH_END\n" +
		`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"/usage could not build its prompt: its shell command failed"}` + "\n" +
		"Error: /usage could not build its prompt: its shell command failed\n" +
		"\nAM_USAGE_DONE=1\n"
	_, usage, ok := SplitClaudeProbeOutput(out)
	if !ok || !strings.Contains(usage, "could not build its prompt") {
		t.Fatalf("finished probe not split: ok=%v usage=%q", ok, usage)
	}
	if q, ok := ParseClaudeUsageReport(usage, nil); ok {
		t.Fatalf("an is_error result read as a usage report: %+v", q)
	}
	if q, ok := ParseClaudeUsage(usage, time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC), nil); ok {
		t.Fatalf("an exit-1 error read as plan lines: %+v", q)
	}
	if code, ok := ClaudeProbeExitCode(out); !ok || code != 1 {
		t.Fatalf("exit code not read from the done marker: %d %v", code, ok)
	}
	if reason := ClaudeUsageErrorReason(usage); !strings.Contains(reason, "could not build its prompt") {
		t.Fatalf("failure reason lost: %q", reason)
	}
}

func TestAClaudeUsageProbeThatExitsZeroKeepsTheNormalReading(t *testing.T) {
	t.Parallel()
	out := "\nAM_AUTH_BEGIN\n{\"loggedIn\":true}\n\nAM_AUTH_END\n" +
		`{"type":"result","subtype":"success","is_error":false,"result":"ok"}` + "\n" +
		"Current week: 12% used\n" +
		"\nAM_USAGE_DONE=0\n"
	_, usage, ok := SplitClaudeProbeOutput(out)
	if !ok {
		t.Fatalf("finished probe not split: %q", out)
	}
	if code, ok := ClaudeProbeExitCode(out); !ok || code != 0 {
		t.Fatalf("exit code: %d %v", code, ok)
	}
	if reason := ClaudeUsageErrorReason(usage); reason != "" {
		t.Fatalf("a clean result read as a failure: %q", reason)
	}
	if _, ok := ClaudeProbeExitCode("no marker here"); ok {
		t.Fatal("a missing marker read as an exit code")
	}
}
