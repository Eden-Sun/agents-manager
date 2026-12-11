package agy

import "testing"

func TestLastRecordAtTakesTheLastLineWithCreatedAt(t *testing.T) {
	jsonl := "{\"created_at\":\"2026-01-01T00:00:00Z\"}\n{\"created_at\":\"2026-01-01T00:00:05Z\",\"type\":\"X\"}\nnot json\n{\"type\":\"no time\"}\n"
	if got, ok := LastRecordAt(jsonl); !ok || got != "2026-01-01T00:00:05Z" {
		t.Fatalf("got %q %v", got, ok)
	}
	if _, ok := LastRecordAt("garbage\n[1]"); ok {
		t.Fatal("no record")
	}
}
