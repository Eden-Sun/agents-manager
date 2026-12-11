package agy

import (
	"strings"
	"testing"
)

func TestLastRecordAtTakesTheLastLineWithCreatedAt(t *testing.T) {
	jsonl := "{\"created_at\":\"2026-01-01T00:00:00Z\"}\n{\"created_at\":\"2026-01-01T00:00:05Z\",\"type\":\"X\"}\nnot json\n{\"type\":\"no time\"}\n"
	if got, ok := LastRecordAt(jsonl); !ok || got != "2026-01-01T00:00:05Z" {
		t.Fatalf("got %q %v", got, ok)
	}
	if _, ok := LastRecordAt("garbage\n[1]"); ok {
		t.Fatal("no record")
	}
}

func TestLastAssistantAtIsTheNewestAssistantRowWithATimestamp(t *testing.T) {
	jsonl := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","content":"first","created_at":"2026-01-01T00:00:00Z"}`,
		`{"type":"USER_INPUT","content":"hi","created_at":"2026-01-01T00:00:05Z"}`,
		`{"type":"NOTIFY_USER","content":{"message":"second"},"created_at":"2026-01-01T00:00:09Z"}`,
		`{"type":"PLANNER_RESPONSE","content":"no stamp"}`,
		`not json`,
	}, "\n")
	at, ok := LastAssistantAt(jsonl)
	if !ok || at != "2026-01-01T00:00:09Z" {
		t.Fatalf("at = %q, %v", at, ok)
	}
	if _, ok := LastAssistantAt(`{"type":"USER_INPUT","content":"hi","created_at":"x"}`); ok {
		t.Fatal("a user row counted as assistant activity")
	}
}
