package turnerror_test

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const museRefusal = "API error 429 [request_id=b86f5998-0718-49fc-ac92-cd5f093616fd]: Subscription quota exhausted. Your usage window resets at 2099-12-14T00:00:00Z. (rate_limit_error)"

func TestOnlyTheKnownMuseRefusalTextMatches(t *testing.T) {
	for text, want := range map[string]bool{
		museRefusal:                                         true,
		"Subscription quota exhausted.":                     true,
		"the log said: " + museRefusal:                      false,
		"Subscription quota exhausted. I will retry later.": false,
		"API error 500: Subscription quota exhausted.":      false,
	} {
		if _, ok := classify.MuseQuotaRefusal(text); ok != want {
			t.Errorf("%q matched = %v", text, ok)
		}
	}
}

func museHit(t *testing.T, line string, weekly, five *string) (bucket, until string) {
	t.Helper()
	m, q, _, bot := hostMarker(t, "muse", &fakeLimitHost{})
	window := func(at *string) *ports.Window {
		if at == nil {
			return nil
		}
		return &ports.Window{UsedPct: 97, ResetsAt: at}
	}
	q.snaps["muse:local:cc-a"] = &ports.QuotaSnapshot{SevenDay: window(weekly), FiveHour: window(five), Source: "test"}
	if err := m.MarkMuseLimitHit(context.Background(), bot, line); err != nil {
		t.Fatal(err)
	}
	hit := q.snaps["muse:local:cc-a"].LimitHit
	if hit == nil || hit.Until == nil {
		t.Fatalf("want a hit with an end, got %+v", hit)
	}
	if hit.Bucket != nil {
		bucket = *hit.Bucket
	}
	return bucket, *hit.Until
}

func TestAMuseRefusalIsAHitOnTheWindowThatResetsThen(t *testing.T) {
	reset, other := ptrStr("2099-12-14T00:00:00Z"), ptrStr("2099-12-20T00:00:00Z")
	for name, c := range map[string]struct {
		weekly, five *string
		bucket       string
	}{"weekly": {reset, other, "seven_day"}, "five hour": {other, reset, "five_hour"}, "neither": {other, other, ""}} {
		bucket, until := museHit(t, museRefusal, c.weekly, c.five)
		if bucket != c.bucket || until != "2099-12-14T00:00:00.000Z" {
			t.Errorf("%s: bucket %q until %s", name, bucket, until)
		}
	}
}

func TestAMuseHitWithoutATimeEndsAfterTheCap(t *testing.T) {
	before := time.Now()
	_, until := museHit(t, "Subscription quota exhausted.", nil, nil)
	at, err := time.Parse(time.RFC3339, until)
	if err != nil {
		t.Fatal(err)
	}
	if got := at.Sub(before); got < 5*time.Hour-time.Minute || got > 5*time.Hour+time.Minute {
		t.Fatalf("cap %v", got)
	}
}

func TestAMuseAPIBotRefusalIsNotRecorded(t *testing.T) {
	m, q, _, bot := hostMarker(t, "muse", &fakeLimitHost{})
	bot.Model = ptrStr("muse-ember-1.1-api")
	if err := m.MarkMuseLimitHit(context.Background(), bot, museRefusal); err != nil || len(q.snaps) != 0 {
		t.Fatalf("snaps %v err %v", q.snaps, err)
	}
}

func TestAMuseRefusalFillsTheWindowItNamesAndOnlyALaterOneReplacesAStandingHit(t *testing.T) {
	m, q, _, bot := hostMarker(t, "muse", &fakeLimitHost{})
	q.snaps["muse:local:cc-a"] = &ports.QuotaSnapshot{SevenDay: &ports.Window{UsedPct: 97, ResetsAt: ptrStr("2099-12-14T00:00:00Z")}, Source: "test"}
	mark := func(at string) string {
		t.Helper()
		if err := m.MarkMuseLimitHit(context.Background(), bot, "Subscription quota exhausted. Your usage window resets at "+at+"."); err != nil {
			t.Fatal(err)
		}
		return *q.snaps["muse:local:cc-a"].LimitHit.Until
	}
	mark("2099-12-14T00:00:00Z")
	if got := q.snaps["muse:local:cc-a"].SevenDay.UsedPct; got != 100 {
		t.Fatalf("used %v", got)
	}
	if got := mark("2099-12-13T00:00:00Z"); got != "2099-12-14T00:00:00.000Z" {
		t.Fatalf("an earlier refusal replaced the standing hit: %s", got)
	}
	if got := mark("2099-12-20T00:00:00Z"); got != "2099-12-20T00:00:00.000Z" {
		t.Fatalf("a later refusal was dropped: %s", got)
	}
}
