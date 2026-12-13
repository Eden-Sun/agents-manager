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
}
