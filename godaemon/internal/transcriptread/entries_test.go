package transcriptread

import (
	"os"
	"testing"
	"time"
)

func TestUserTextKeepsOnlyWhatAPersonSent(t *testing.T) {
	for line, want := range map[string]string{
		`{"type":"user","message":{"content":"hi"}}`:                                                    "hi",
		`{"type":"user","message":{"content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}}`: "a\nb",
	} {
		if got, ok := UserText(line); !ok || got != want {
			t.Error(line, got, ok)
		}
	}
	for _, line := range []string{
		`{"type":"assistant","message":{"content":"hi"}}`,
		`{"type":"user","isMeta":true,"message":{"content":"hi"}}`,
		`{"type":"user","isCompactSummary":true,"message":{"content":"This session is being continued"}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result"}]}}`,
		`{"type":"user","message":{"content":"  <task-notification>x"}}`,
		`not json`,
	} {
		if got, ok := UserText(line); ok {
			t.Error(line, got)
		}
	}
}

func TestTheStarterCarriesTheTimestampOfTheEntryThatGaveItsKind(t *testing.T) {
	o, ok := StarterOrigin(`{"type":"user","origin":{"kind":"human"},"timestamp":"2026-11-22T01:21:00.000Z","message":{"content":"A"}}
{"type":"assistant","message":{"content":[]}}
{"type":"user","timestamp":"2026-11-22T01:30:09.000Z","message":{"content":"wake"}}
`)
	if !ok || o.Kind != "human" || o.Timestamp == nil || *o.Timestamp != "2026-11-22T01:21:00.000Z" {
		t.Fatal(o, ok)
	}
	if o, ok = StarterOrigin(`{"type":"user","origin":{"kind":"human"}}`); !ok || o.Timestamp != nil {
		t.Fatal(o, ok)
	}
	if _, ok = StarterOrigin(`{"type":"user","message":{"content":"old"}}`); ok {
		t.Fatal("no origin")
	}
}

func TestOnlyACLIStartedClaudeTurnInItsOwnRootCounts(t *testing.T) {
	cfg := t.TempDir()
	p := cfg + "/projects/-w/s.jsonl"
	write(t, p, `{"type":"user","origin":{"kind":"task-notification"}}`+"\n")
	f := localBot("claude")
	f.claude = cfg
	if !StartedByCLI(ctx, files, f, "claude", p) {
		t.Fatal("task notification")
	}
	if StartedByCLI(ctx, files, f, "codex", p) || StartedByCLI(ctx, files, localBot("claude"), "claude", p) {
		t.Fatal("other kind or foreign root")
	}
}

func TestCodexSessionLogPicksTheNewestDayAndStaysInsideSessions(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	write(t, home+"/sessions/2026/01/01/rollout-a-abc.jsonl", "old")
	newer := home + "/sessions/2026/02/01/rollout-a-abc.jsonl"
	newest := home + "/sessions/2026/02/01/rollout-b-abc.jsonl"
	write(t, newer, "x")
	write(t, newest, "y")
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(newer, past, past); err != nil {
		t.Fatal(err)
	}
	got, ok := CodexSessionLog(ctx, files, home, " abc ")
	want, err := files.Canonicalize(ctx, newest)
	if err != nil || !ok || got != want {
		t.Fatal(got, ok, err)
	}
	write(t, outside+"/x.jsonl", "secret")
	symlink(t, outside+"/x.jsonl", home+"/sessions/2026/02/01/rollout-z-evil.jsonl")
	for _, id := range []string{"evil", "missing", "../abc", ""} {
		if got, ok := CodexSessionLog(ctx, files, home, id); ok {
			t.Error(id, got)
		}
	}
}
