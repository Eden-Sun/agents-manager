package codexreset

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func forecastAt(at time.Time) map[string]any {
	return map[string]any{"updated_at": at.Format(time.RFC3339), "last_reset_at": nil, "official_signal": nil}
}

func feedOf(at time.Time, posts ...map[string]any) map[string]any {
	tweets := make([]any, 0, len(posts))
	for _, p := range posts {
		tweets = append(tweets, p)
	}
	return map[string]any{"fetched_at": at.Format(time.RFC3339), "stale": false, "tweets": tweets}
}

func post(id, kind string, at time.Time, text, url string) map[string]any {
	return map[string]any{"id": id, "kind": kind, "at": at.Format(time.RFC3339), "text": text, "url": url}
}

func mustUpdate(t *testing.T, old State, forecast, feed map[string]any) State {
	t.Helper()
	next, err := update(old, forecast, feed, testNow)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	return next
}

func TestTheFirstRoundOnlyRecordsTheBaseline(t *testing.T) {
	first := mustUpdate(t, State{}, forecastAt(testNow),
		feedOf(testNow, post("1", "signal", testNow, "Global reset later today", "https://x.com/a/status/1")))
	if !first.Initialized || !slices.Contains(first.Seen, "1") {
		t.Fatalf("baseline not recorded: initialized=%v seen=%q", first.Initialized, first.Seen)
	}
	if first.Snapshot.Notice != nil {
		t.Fatalf("first round notified %q, want no notice before a baseline exists", first.Snapshot.Notice.ID)
	}
}

func TestAChangedPostNotifiesOnceAndRestartAndRepeatKeepTheSameNotice(t *testing.T) {
	f := forecastAt(testNow)
	baseline := mustUpdate(t, State{}, f, feedOf(testNow, post("1", "signal", testNow, "Global reset later today", "https://x.com/a/status/1")))
	changed := mustUpdate(t, baseline, f, feedOf(testNow, post("2", "signal", testNow, "Global reset later today", "https://x.com/a/status/2")))
	if got := changed.Snapshot.Notice; got == nil || got.ID != "2" {
		t.Fatalf("changed notice = %+v, want post 2", got)
	}

	raw, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	var restarted State
	if err := json.Unmarshal(raw, &restarted); err != nil {
		t.Fatal(err)
	}
	repeated := mustUpdate(t, restarted, f, feedOf(testNow, post("2", "signal", testNow, "Global reset later today", "https://x.com/a/status/2")))
	if got := repeated.Snapshot.Notice; got == nil || got.ID != "2" {
		t.Fatalf("repeat after restart notice = %+v, want the same post 2", got)
	}
	for _, id := range []string{"1", "2"} {
		if !slices.Contains(restarted.Seen, id) {
			t.Fatalf("restarted state forgot announced post %s: seen=%q", id, restarted.Seen)
		}
	}
	if !slices.Equal(repeated.Seen, changed.Seen) {
		t.Fatalf("seen after restart+repeat = %q, want %q", repeated.Seen, changed.Seen)
	}

	third := mustUpdate(t, repeated, f, feedOf(testNow.Add(time.Minute),
		post("3", "signal", testNow.Add(time.Minute), "Global reset later today", "https://x.com/a/status/3"),
		post("2", "signal", testNow, "Global reset later today", "https://x.com/a/status/2")))
	if got := third.Snapshot.Notice; got == nil || got.ID != "3" {
		t.Fatalf("a genuinely new post after a repeat notice = %+v, want post 3", got)
	}
}

func TestAnUpcomingSignalThatOnlyAgesNeverCreatesAnotherNotice(t *testing.T) {
	baseline := mustUpdate(t, State{}, forecastAt(testNow), feedOf(testNow))
	f := forecastAt(testNow)
	f["official_signal"] = map[string]any{"id": "post-2", "summary": "reset soon", "age_hours": 1}
	announced := mustUpdate(t, baseline, f, feedOf(testNow))
	id := ""
	if got := announced.Snapshot.Notice; got != nil {
		id = got.ID
	}
	if !strings.HasPrefix(id, "upcoming:") {
		t.Fatalf("announced notice = %q, want an upcoming notice", id)
	}

	f2 := forecastAt(testNow)
	f2["official_signal"] = map[string]any{"id": "post-2", "summary": "reset soon", "age_hours": 2}
	repeated := mustUpdate(t, announced, f2, feedOf(testNow))
	if !slices.Equal(repeated.Seen, announced.Seen) {
		t.Fatalf("aging changed seen: %q -> %q", announced.Seen, repeated.Seen)
	}
	if got := repeated.Snapshot.Notice; got == nil || got.ID != id {
		t.Fatalf("aging produced notice %+v, want the same %q", got, id)
	}
}

func TestOnlyAnnouncedKindsAndRealSignalsCountAndAStaleInputIsRejected(t *testing.T) {
	banked := mustUpdate(t, State{}, forecastAt(testNow),
		feedOf(testNow, post("1", "banked", testNow, "Banked credits", "https://x.com/a/status/1")))
	if banked.Snapshot.Upcoming || banked.Snapshot.LastResetAt != nil {
		t.Fatalf("banked post promised a reset: upcoming=%v last_reset_at=%v", banked.Snapshot.Upcoming, banked.Snapshot.LastResetAt)
	}

	odds := forecastAt(testNow)
	odds["probabilities"] = map[string]any{"rounded_24h": 99}
	if mustUpdate(t, State{}, odds, feedOf(testNow)).Snapshot.Upcoming {
		t.Fatal("forecast odds without an official signal were treated as an upcoming reset")
	}

	signal := forecastAt(testNow)
	signal["official_signal"] = map[string]any{"summary": "Global reset later today"}
	if !mustUpdate(t, State{}, signal, feedOf(testNow)).Snapshot.Upcoming {
		t.Fatal("an official signal did not mark the reset upcoming")
	}

	stale := feedOf(testNow)
	stale["stale"] = true
	if _, err := update(State{}, forecastAt(testNow), stale, testNow); err == nil {
		t.Fatal("a stale feed was accepted")
	}
	if _, err := update(State{}, forecastAt(testNow.Add(-2*time.Hour)), feedOf(testNow), testNow); err == nil {
		t.Fatal("a forecast 2h old was accepted")
	}
}

func TestAConfirmedResetNotifiesAndUntrustedLinksFallBackToTheSource(t *testing.T) {
	f := forecastAt(testNow)
	baseline := mustUpdate(t, State{}, f, feedOf(testNow))

	withScript := mustUpdate(t, baseline, f, feedOf(testNow, post("1", "signal", testNow, "Global reset later today", "javascript:alert(1)")))
	if got := withScript.Snapshot.Notice; got == nil || got.URL != Source {
		t.Fatalf("javascript link notice = %+v, want the source home %q", got, Source)
	}
	withEvil := mustUpdate(t, baseline, f, feedOf(testNow, post("2", "signal", testNow, "Global reset later today", "https://evil.example/x")))
	if got := withEvil.Snapshot.Notice; got == nil || got.URL != Source {
		t.Fatalf("foreign-domain notice = %+v, want the source home %q", got, Source)
	}
	withX := mustUpdate(t, baseline, f, feedOf(testNow, post("3", "signal", testNow, "Global reset later today", "https://x.com/a/status/3")))
	if got := withX.Snapshot.Notice; got == nil || !strings.HasPrefix(got.URL, "https://x.com/") {
		t.Fatalf("allowed x.com link notice = %+v, want it kept", got)
	}

	confirmed := forecastAt(testNow)
	confirmed["last_reset_at"] = testNow.Format(time.RFC3339)
	reset := mustUpdate(t, withX, confirmed, feedOf(testNow))
	if got := reset.Snapshot.Notice; got == nil || !strings.HasPrefix(got.ID, "reset:") || got.URL != Source {
		t.Fatalf("confirmed reset notice = %+v, want a reset: notice pointing at the source", got)
	}
	if reset.Snapshot.LastResetAt == nil {
		t.Fatal("confirmed reset did not record last_reset_at")
	}
}

func TestUpcomingWindow(t *testing.T) {
	const at = "2026-12-12T10:00:00Z"
	const target = "2026-12-12T11:00:00Z"
	fallback := map[string]any{"end_at": target}
	for _, tc := range []struct {
		name                   string
		signalAt, window, last any
		want                   string
	}{
		{"missing signal", nil, nil, nil, ""},
		{"missing window", at, nil, nil, ""},
		{"bad window", at, []any{}, nil, ""},
		{"missing signal time", nil, fallback, nil, ""},
		{"bad signal time", 123, fallback, nil, ""},
		{"missing target", at, map[string]any{}, nil, ""},
		{"bad target", at, map[string]any{"target_at": "bad", "end_at": target}, nil, ""},
		{"non-string target", at, map[string]any{"target_at": []any{}, "end_at": target}, nil, ""},
		{"oversized", at, map[string]any{"end_at": "2026-12-12T11:00:00." + strings.Repeat("0", 1000) + "Z"}, nil, ""},
		{"bad fallback", at, map[string]any{"end_at": true}, nil, ""},
		{"too far", at, map[string]any{"target_at": "2026-12-26T12:00:00.001Z"}, nil, ""},
		{"boundary", at, map[string]any{"target_at": "2026-12-26T12:00:00Z"}, nil, "2026-12-26T12:00:00.000Z"},
		{"equal", at, map[string]any{"target_at": at}, nil, ""},
		{"earlier", target, map[string]any{"target_at": at}, nil, ""},
		{"already reset", at, fallback, target, ""},
		{"invalid reset", at, fallback, false, ""},
		{"past fallback", at, fallback, at, "2026-12-12T11:00:00.000Z"},
		{"null target", at, map[string]any{"target_at": nil, "end_at": target}, nil, "2026-12-12T11:00:00.000Z"},
		{"offset", at, map[string]any{"target_at": "2026-12-12T20:01:02.123456+08:00", "target_kind": []any{}}, nil, "2026-12-12T12:01:02.123Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := forecastAt(testNow)
			if tc.signalAt != nil || tc.window != nil {
				f["official_signal"] = map[string]any{"at": tc.signalAt, "window": tc.window}
			}
			f["last_reset_at"] = tc.last
			snap := mustUpdate(t, State{}, f, feedOf(testNow)).Snapshot
			got, exists := snap.view()["upcoming_window"]
			var want any
			if tc.want != "" {
				want = map[string]any{"target_at": tc.want, "kind": "estimate"}
			}
			if !exists || !reflect.DeepEqual(got, want) {
				t.Fatalf("window = %v, present = %v, want %v", got, exists, want)
			}
		})
	}
}

func TestDerivedWindowFromSummaryText(t *testing.T) {
	for _, tc := range []struct {
		name    string
		at      string
		summary string
		want    string
	}{
		{"announced example", "2026-12-27T01:21:52Z", "Tomorrow there is another one to celebrate the holidays. Lands by 4pm PST.", "2026-12-28T00:00:00.000Z"},
		{"no day word later today", "2026-12-26T20:00:00Z", "Lands by 4pm PST", "2026-12-27T00:00:00.000Z"},
		{"no day word already passed", "2026-12-27T01:21:52Z", "Lands by 4pm PST", "2026-12-28T00:00:00.000Z"},
		{"tonight", "2026-12-27T01:21:52Z", "Lands by 11pm PST tonight", "2026-12-27T07:00:00.000Z"},
		{"tonight already passed", "2026-12-27T01:21:52Z", "Lands by 4pm PST tonight", ""},
		{"two times", "2026-12-27T01:21:52Z", "by 4pm PST today, another by 5pm PST tomorrow", ""},
		{"no zone", "2026-12-27T01:21:52Z", "Lands by 4pm tomorrow", ""},
		{"contradictory days", "2026-12-27T01:21:52Z", "today it lands by 4pm PST, tomorrow too", ""},
		{"shortly after midnight there", "2026-12-27T08:05:00Z", "tomorrow by 4pm PST", "2026-12-29T00:00:00.000Z"},
		{"utc date ahead of local date", "2026-12-27T07:40:00Z", "tomorrow by 4pm PST", "2026-12-28T00:00:00.000Z"},
		{"dst spring forward day", "2026-03-07T20:00:00Z", "tomorrow by 4pm PDT", "2026-03-08T23:00:00.000Z"},
		{"dst fall back day", "2026-10-31T19:00:00Z", "tomorrow by 4pm PST", "2026-11-02T00:00:00.000Z"},
		{"minutes space and PT", "2026-12-27T01:21:52Z", "by 4:30 PM PT tomorrow", "2026-12-28T00:30:00.000Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tc.at)
			if err != nil {
				t.Fatal(err)
			}
			now := at.Add(time.Hour)
			f := forecastAt(now)
			f["official_signal"] = map[string]any{"at": tc.at, "summary": tc.summary, "window": nil}
			next, err := update(State{}, f, feedOf(now), now)
			if err != nil {
				t.Fatal(err)
			}
			got := next.Snapshot.UpcomingWindow
			if tc.want == "" {
				if got != nil {
					t.Fatalf("window = %+v, want nil", got)
				}
				return
			}
			if got == nil || got.TargetAt != tc.want || got.Kind != "deadline" {
				t.Fatalf("window = %+v, want %s deadline", got, tc.want)
			}
		})
	}
}

func TestSourceWindowWinsOverDerivedAndNoticeIDStays(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	f := forecastAt(now)
	signal := map[string]any{"at": "2026-12-27T01:21:52Z", "summary": "Tomorrow there is another one to celebrate the holidays. Lands by 4pm PST.", "window": nil}
	f["official_signal"] = signal
	baseline, err := update(State{}, forecastAt(now), feedOf(now), now)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := update(baseline, f, feedOf(now), now)
	if err != nil {
		t.Fatal(err)
	}
	if got := derived.Snapshot.UpcomingWindow; got == nil || got.TargetAt != "2026-12-28T00:00:00.000Z" || got.Kind != "deadline" {
		t.Fatalf("derived window = %+v", got)
	}
	notice := derived.Snapshot.Notice
	if notice == nil {
		t.Fatal("derived window round produced no notice")
	}
	signal["window"] = map[string]any{"target_at": "2026-12-29T12:00:00Z"}
	withWindow, err := update(derived, f, feedOf(now), now)
	if err != nil {
		t.Fatal(err)
	}
	if got := withWindow.Snapshot.UpcomingWindow; got == nil || got.TargetAt != "2026-12-29T12:00:00.000Z" || got.Kind != "estimate" {
		t.Fatalf("source window = %+v, want the source target", got)
	}
	if got := withWindow.Snapshot.Notice; got == nil || got.ID != notice.ID {
		t.Fatalf("notice changed when the source window arrived: %+v, want id %s", got, notice.ID)
	}
}
