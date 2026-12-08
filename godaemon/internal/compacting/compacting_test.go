package compacting

import (
	"testing"
	"time"
)

func at(secs int64) time.Time { return time.Unix(1_790_000_000+secs, 0).UTC() }

func ok(t *testing.T, cond bool, what string) {
	t.Helper()
	if !cond {
		t.Fatal(what)
	}
}

func since(t *testing.T, tr *Tracker, id string, now, want int64) {
	t.Helper()
	got, found := tr.SinceAt(id, at(now))
	if !found || !got.Equal(at(want)) {
		t.Fatalf("since = %v %v, want %v", got, found, at(want))
	}
}

func TestAPreCompactHookMarksTheRunUntilTheSessionOrTheTurnEnds(t *testing.T) {
	tr, id := New(), "r"
	ok(t, tr.Begin(id, at(0)), "new mark")
	ok(t, !tr.Begin(id, at(3)), "duplicate")
	if got := tr.JSONAt(id, at(5)); got == nil || *got != "2026-09-21T14:13:20.000Z" {
		t.Fatal(got)
	}
	ok(t, tr.End(id), "end")
	ok(t, tr.JSONAt(id, at(5)) == nil, "cleared")
	ok(t, tr.Begin(id, at(6)), "again")
	since(t, tr, id, 7, 6)
	ok(t, tr.End(id), "end 2")
	ok(t, !tr.End(id), "nothing left")
}

func TestAMarkGoesStaleAfterTenMinutesWithoutAnEndEvent(t *testing.T) {
	tr := New()
	tr.Begin("a", at(0))
	since(t, tr, "a", StaleSecs, 0)
	ok(t, tr.HookIsActive("a", at(StaleSecs)), "active")
	ok(t, !tr.HookIsActive("a", at(StaleSecs+1)), "stale hook")
	ok(t, tr.JSONAt("a", at(StaleSecs+1)) == nil, "stale")
	ok(t, tr.Begin("a", at(StaleSecs+1)), "new round")
	since(t, tr, "a", StaleSecs+2, StaleSecs+1)
	tr.Begin("s", at(0))
	ok(t, tr.ObserveScreen("s", true, at(StaleSecs+1)), "new spinner")
	since(t, tr, "s", StaleSecs+2, StaleSecs+1)
	ok(t, !tr.HookIsActive("s", at(StaleSecs+2)), "screen mark is not a hook mark")
	ok(t, !tr.Begin("s", at(StaleSecs+3)), "keeps start")
	since(t, tr, "s", StaleSecs+4, StaleSecs+1)
}

func TestTheScreenSpinnerMarksAndOnlyTheScreenClearsItsOwnMark(t *testing.T) {
	tr := New()
	ok(t, tr.ObserveScreen("r", true, at(0)), "mark")
	ok(t, !tr.ObserveScreen("r", true, at(3)), "same")
	since(t, tr, "r", 3, 0)
	ok(t, tr.ObserveScreen("r", false, at(4)), "clear")
	ok(t, tr.JSONAt("r", at(4)) == nil, "cleared")
}

func TestAScreenClearDoesNotDropAMarkTheHookSet(t *testing.T) {
	tr := New()
	tr.Begin("r", at(0))
	ok(t, !tr.ObserveScreen("r", false, at(1)), "hook mark stays")
	since(t, tr, "r", 2, 0)
}

func TestAHookAfterTheScreenMarkKeepsTheEarlierStart(t *testing.T) {
	tr := New()
	tr.ObserveScreen("r", true, at(0))
	ok(t, !tr.Begin("r", at(7)), "not new")
	since(t, tr, "r", 8, 0)
	ok(t, !tr.ObserveScreen("r", false, at(9)), "hook mark stays")
}

func TestTheSpinnerLineIsRecognisedAndAQuotationIsNot(t *testing.T) {
	ok(t, ScreenShows("some reply\n✻ Compacting conversation… (12s · esc to interrupt)"), "spinner")
	ok(t, ScreenShows("Compacting conversation..."), "plain")
	for _, no := range []string{"我在解釋 Compacting conversation 這行是什麼意思", "Compacted while idle, before the prompt cache expired", ""} {
		ok(t, !ScreenShows(no), no)
	}
}

func TestARunThatEndedLosesItsMark(t *testing.T) {
	tr := New()
	tr.Begin("r", at(0))
	tr.Begin("kept", at(0))
	tr.RetainRuns([]string{"kept"})
	ok(t, tr.JSONAt("r", at(1)) == nil, "dropped")
	ok(t, tr.JSONAt("kept", at(1)) != nil, "kept")
}

func TestAMainConversationEventClearsAHookMarkOnlyAfterTheGrace(t *testing.T) {
	tr := New()
	tr.Begin("r", at(0))
	ok(t, !tr.MainActivity("r", at(HookGraceSecs)), "grace")
	since(t, tr, "r", HookGraceSecs, 0)
	ok(t, tr.MainActivity("r", at(HookGraceSecs+1)), "cleared")
	ok(t, tr.JSONAt("r", at(HookGraceSecs+2)) == nil, "gone")
	ok(t, !tr.MainActivity("r", at(HookGraceSecs+3)), "nothing left")
}

func TestAMainConversationEventNeverClearsAScreenMark(t *testing.T) {
	tr := New()
	tr.ObserveScreen("r", true, at(0))
	ok(t, !tr.MainActivity("r", at(HookGraceSecs+10)), "screen mark")
	since(t, tr, "r", HookGraceSecs+10, 0)
	ok(t, tr.ObserveScreen("r", false, at(HookGraceSecs+11)), "screen clears")
}
