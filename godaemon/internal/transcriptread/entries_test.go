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

func TestScheduledRowsAreNotUserTextAndAreFoundByPromptID(t *testing.T) {
	full := `{"type":"user","promptId":"p1","turnOrigin":"scheduled","wakeupSource":"schedule_wakeup","scheduledTaskId":"961e3f68","promptSource":"system","isMeta":true,"timestamp":"2026-12-28T01:21:52Z","message":{"role":"user","content":"do the thing"}}`
	partial := `{"type":"user","promptId":"p2","turnOrigin":"scheduled","message":{"role":"user","content":"later"}}`
	byTask := `{"type":"user","promptId":"p3","promptSource":"system","scheduledTaskId":"abc","message":{"role":"user","content":"task thing"}}`
	notification := `{"type":"user","promptId":"p4","promptSource":"system","turnOrigin":"task_notification","message":{"role":"user","content":"bg done"}}`
	for _, line := range []string{full, partial, byTask} {
		if _, ok := UserText(line); ok {
			t.Error("scheduled row counted as user text:", line)
		}
	}
	if _, ok := UserText(notification); !ok {
		t.Error("task notification row must not be reclassified by the scheduled predicate")
	}
	log := full + "\n" + partial + "\n" + byTask + "\n" + notification + "\n"
	r, ok := ScheduledByPromptID(log, "p1")
	taskID, text, at := r.TaskID, r.Text, r.At
	if !ok || taskID != "961e3f68" || text != "do the thing" || at != "2026-12-28T01:21:52Z" {
		t.Fatal(taskID, text, at, ok)
	}
	r, ok = ScheduledByPromptID(log, "p3")
	if taskID, text = r.TaskID, r.Text; !ok || taskID != "abc" || text != "task thing" {
		t.Fatal(taskID, text, ok)
	}
	if _, ok = ScheduledByPromptID(log, "p4"); ok {
		t.Fatal("task notification must not resolve as scheduled")
	}
	if _, ok = ScheduledByPromptID(log, "missing"); ok {
		t.Fatal("unknown prompt id must not resolve")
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
