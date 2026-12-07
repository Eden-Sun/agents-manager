package releasetriagecheck

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestFirstRunRecordsTheInstalledBaselineAndReturnsNothingPending(t *testing.T) {
	l := newFakeLedger()
	all := claudeSections(t)
	r, err := checkFromFeed(l, "claude", all, strPtr("2.1.278 (Claude Code)"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.From != "2.1.278" || r.To != "2.1.278" || len(r.Pending) != 0 {
		t.Fatalf("report: %+v", r)
	}
	if row := l.get("claude", "2.1.278"); row == nil || row.Status != StatusEmpty {
		t.Fatalf("baseline row: %+v", row)
	}
	if r, err := checkFromFeed(l, "claude", all, nil, nil); err != nil || len(r.Pending) != 0 {
		t.Fatalf("second run: %+v %v", r, err)
	}
	if _, err := checkFromFeed(newFakeLedger(), "claude", all, nil, nil); err == nil {
		t.Fatal("empty ledger without installed must fail")
	}
}

func TestReplay2_1_275To278GivesARowPerVersionAnd276IsEmpty(t *testing.T) {
	l := newFakeLedger()
	all := claudeSections(t)
	r, err := checkFromFeed(l, "claude", all, nil, strPtr("2.1.275"))
	if err != nil {
		t.Fatal(err)
	}
	if r.From != "2.1.275" || r.To != "2.1.278" {
		t.Fatalf("from/to = %s/%s", r.From, r.To)
	}
	if l.count("claude") != 3 {
		t.Fatalf("rows = %d, want 3", l.count("claude"))
	}
	if row := l.get("claude", "2.1.276"); row.Status != StatusEmpty {
		t.Fatalf("2.1.276 status = %s", row.Status)
	}
	if got := versionsOf(r); !reflect.DeepEqual(got, []string{"2.1.277", "2.1.278"}) {
		t.Fatalf("pending = %v", got)
	}
	v277 := r.Pending[0]
	if !hasKeptID(v277.Kept, "b61f2b664d") || !hasKeptID(v277.Kept, "4257013a6a") {
		t.Fatalf("2.1.277 kept = %+v", v277.Kept)
	}
	if v277.DroppedCount <= 20 || len(v277.Kept)+len(v277.Unmatched)+v277.DroppedCount != 87 {
		t.Fatalf("2.1.277 counts: kept=%d unmatched=%d dropped=%d", len(v277.Kept), len(v277.Unmatched), v277.DroppedCount)
	}
}

func hasKeptID(kept []KeptOut, id string) bool {
	for _, k := range kept {
		if k.ID == id && len(k.Categories) > 0 {
			return true
		}
	}
	return false
}

func TestRerunBeforeDispatchStillReportsTheSamePendingVersions(t *testing.T) {
	l := newFakeLedger()
	all := claudeSections(t)
	first, err := checkFromFeed(l, "claude", all, nil, strPtr("2.1.275"))
	if err != nil || len(first.Pending) != 2 {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := checkFromFeed(l, "claude", all, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.From != "2.1.278" {
		t.Fatalf("from = %s, want ledger max 2.1.278", second.From)
	}
	if !reflect.DeepEqual(versionsOf(second), versionsOf(first)) {
		t.Fatalf("rerun pending %v, first %v", versionsOf(second), versionsOf(first))
	}
	l.dispatch("claude", "2.1.277", time.Now(), 1)
	l.dispatch("claude", "2.1.278", time.Now(), 1)
	third, err := checkFromFeed(l, "claude", all, nil, strPtr("2.1.275"))
	if err != nil {
		t.Fatal(err)
	}
	if len(third.Pending) != 0 {
		t.Fatalf("dispatched rows must not be pending: %v", versionsOf(third))
	}
}

func TestANewUpstreamVersionAfterTheBaselineIsTheOnlyPending(t *testing.T) {
	l := newFakeLedger()
	var old []Section
	for _, s := range claudeSections(t) {
		if s.Version != "2.1.278" {
			old = append(old, s)
		}
	}
	if _, err := checkFromFeed(l, "claude", old, strPtr("2.1.277"), nil); err != nil {
		t.Fatal(err)
	}
	r, err := checkFromFeed(l, "claude", claudeSections(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.From != "2.1.277" || r.To != "2.1.278" || !reflect.DeepEqual(versionsOf(r), []string{"2.1.278"}) {
		t.Fatalf("report: %+v", r)
	}
	found := false
	for _, k := range r.Pending[0].Kept {
		if strings.Contains(k.Text, "Auto mode server") {
			found = true
		}
	}
	if !found {
		t.Fatal("the /status entry must be kept")
	}
}

func TestStaleDispatchGoesBackToPendingAndFailsAfterThreeAttempts(t *testing.T) {
	l := newFakeLedger()
	es := entriesOf(t, "claude", claudeSections(t), "2.1.277")
	if err := l.InsertVersion("claude", "2.1.277", es); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for round := 1; round <= 3; round++ {
		l.dispatch("claude", "2.1.277", now, 1)
		if err := requeueStale(l, "claude", now); err != nil || l.get("claude", "2.1.277").Status != StatusDispatched {
			t.Fatalf("round %d: fresh dispatch must not requeue", round)
		}
		l.get("claude", "2.1.277").DispatchedAt = strPtr(now.Add(-7 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z"))
		if err := requeueStale(l, "claude", now); err != nil {
			t.Fatal(err)
		}
		want := StatusPending
		if round == 3 {
			want = StatusFailed
		}
		if got := l.get("claude", "2.1.277").Status; got != want {
			t.Fatalf("round %d: status %s, want %s", round, got, want)
		}
	}
	if row := l.get("claude", "2.1.277"); row.Attempts != 3 {
		t.Fatalf("attempts = %d, want 3", row.Attempts)
	}
}

func TestUnsupportedKindIsAnError(t *testing.T) {
	if _, err := checkFromFeed(newFakeLedger(), "herdr", claudeSections(t), strPtr("1.0.0"), nil); err == nil {
		t.Fatal("herdr has no triage rules")
	}
}

func TestExplicitTargetRejectsMissingVersionsAndBoundsNewerFeedEntries(t *testing.T) {
	l := newFakeLedger()
	all := sourceSections("agy", "## 1.5.5\n- Fixed hooks in future\n## 1.5.3\n- Fixed old hooks")
	if _, err := check(l, "agy", all, strPtr("1.5.3"), nil, "1.5.4", time.Now(), func(string) {}); err == nil {
		t.Fatal("missing target must be rejected")
	}
	if l.count("agy") != 0 {
		t.Fatal("rejected check must not write")
	}
	all = sourceSections("agy", "## 1.5.5\n- Fixed future hooks\n## 1.5.4\n- Fixed target hooks")
	r, err := check(l, "agy", all, nil, strPtr("1.5.3"), "1.5.4", time.Now(), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if r.To != "1.5.4" || !reflect.DeepEqual(versionsOf(r), []string{"1.5.4"}) {
		t.Fatalf("report: %+v", r)
	}
}

func TestPendingIsSortedOldestFirstNumerically(t *testing.T) {
	l := newFakeLedger()
	var all []Section
	for _, v := range []string{"0.10.0", "0.9.1", "0.9.0", "0.2.5"} {
		all = append(all, Section{Version: v, Body: "- Fixed `--resume` hanging"})
	}
	r, err := checkFromFeed(l, "claude", all, nil, strPtr("0.2.5"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(versionsOf(r), []string{"0.9.0", "0.9.1", "0.10.0"}) {
		t.Fatalf("pending = %v", versionsOf(r))
	}
}

func TestAgyFirstRunBaselineAndNewVersionFlow(t *testing.T) {
	l := newFakeLedger()
	all := sourceSections("agy", fixture(t, "agy_1.4.4-1.4.6.md"))
	if r, err := checkFromFeed(l, "agy", all, strPtr("1.4.4"), nil); err != nil || len(r.Pending) != 0 {
		t.Fatalf("baseline: %+v %v", r, err)
	}
	r, err := checkFromFeed(l, "agy", all, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(versionsOf(r), []string{"1.4.5", "1.4.6"}) || len(r.Pending[1].Kept) != 3 {
		t.Fatalf("report: %+v", r)
	}
}

func TestGrokStableWindowLandsOneRowPerVersionAndIsTriagedOnce(t *testing.T) {
	l := newFakeLedger()
	all := sourceSections("grok", fixture(t, "grok_1.0.67.external.md"))
	r, err := checkFromFeed(l, "grok", all, nil, strPtr("1.0.62"))
	if err != nil {
		t.Fatal(err)
	}
	if r.From != "1.0.62" || r.To != "1.0.67" || !reflect.DeepEqual(versionsOf(r), []string{"1.0.63", "1.0.64", "1.0.65", "1.0.66", "1.0.67"}) {
		t.Fatalf("report: %+v", r)
	}
	if l.count("grok") != 5 {
		t.Fatalf("rows = %d", l.count("grok"))
	}
	again, err := checkFromFeed(l, "grok", all, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.From != "1.0.67" || again.To != "1.0.67" || len(again.Pending) != 5 || l.count("grok") != 5 {
		t.Fatalf("again: %+v rows=%d", again, l.count("grok"))
	}
}
