package turnerror_test

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type noFiveHourHost struct {
	fakeLimitHost
	exempt   bool
	asked    []ports.QuotaKey
	recorded []quota.LimitHit
}

func (h *noFiveHourHost) NoFiveHour(key ports.QuotaKey) bool {
	h.asked = append(h.asked, key)
	return h.exempt
}

func (h *noFiveHourHost) ClaudeLimitRecorded(_ context.Context, _ db.Bot, hit quota.LimitHit) {
	h.recorded = append(h.recorded, hit)
}

const (
	sessionLimitLine = "You've hit your session limit · resets 5pm"
	weeklyLimitLine  = "You've hit your weekly limit · resets Mon 9am"
)

func noFiveHourMarker(t *testing.T, exempt bool) (*turnerror.Marker, *fakeQuotaAccess, *noFiveHourHost, db.Bot) {
	t.Helper()
	w := newWorld(t, "claude", "", inFlight)
	w.exec("UPDATE bots SET identity='cc0' WHERE id='b1'")
	clock := portstest.NewFakeClock(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC).UnixMilli())
	q := &fakeQuotaAccess{snaps: map[ports.QuotaKey]*ports.QuotaSnapshot{}}
	host := &noFiveHourHost{exempt: exempt}
	m := turnerror.NewMarker(turnerror.MarkerDeps{DB: w.store, Clock: clock, Quotas: q, Host: host})
	return m, q, host, db.Bot{ID: "b1", Kind: "claude", Identity: ptrStr("cc0")}
}

func recordedBucket(t *testing.T, q *fakeQuotaAccess) string {
	t.Helper()
	if len(q.snaps) != 1 {
		t.Fatalf("exactly one quota key must be written, got %v", q.snaps)
	}
	for _, snap := range q.snaps {
		if snap == nil || snap.LimitHit == nil || snap.LimitHit.Bucket == nil {
			t.Fatalf("the written snapshot must carry a bucketed limit hit, got %+v", snap)
		}
		return *snap.LimitHit.Bucket
	}
	return ""
}

func TestAFiveHourBannerOnAnIdentityWithoutThatWindowIsNotRecordedOwedOrAnnounced(t *testing.T) {
	m, q, host, bot := noFiveHourMarker(t, true)
	ctx := context.Background()
	if err := m.MarkClaudeLimitHit(ctx, bot, sessionLimitLine); err != nil {
		t.Fatalf("an exempt banner is not an error: %v", err)
	}
	if len(host.asked) == 0 {
		t.Fatal("the five-hour banner must be checked against the no-five-hour rule")
	}
	if len(q.snaps) != 0 || host.stamped != 0 || len(host.recorded) != 0 {
		t.Fatalf("nothing may be written, stamped or announced: snaps=%v stamped=%d recorded=%d", q.snaps, host.stamped, len(host.recorded))
	}
	if hit := m.OwedLimitHit(ctx, bot, ptrStr("cc0")); hit != nil {
		t.Fatalf("an exempt banner must not leave an owed hit that blocks dispatch, got %+v", hit)
	}
}

func TestAWeeklyBannerOnAnIdentityWithoutAFiveHourWindowStillRecords(t *testing.T) {
	m, q, host, bot := noFiveHourMarker(t, true)
	if err := m.MarkClaudeLimitHit(context.Background(), bot, weeklyLimitLine); err != nil {
		t.Fatalf("mark weekly hit: %v", err)
	}
	if got := recordedBucket(t, q); got != "seven_day" {
		t.Fatalf("the weekly hit must be recorded on the weekly bucket, got %q", got)
	}
	if host.stamped != 1 || len(host.recorded) != 1 {
		t.Fatalf("the weekly hit must be stamped and announced once: stamped=%d recorded=%d", host.stamped, len(host.recorded))
	}
}

func TestAFiveHourBannerOnAnOrdinaryIdentityStillRecords(t *testing.T) {
	m, q, host, bot := noFiveHourMarker(t, false)
	if err := m.MarkClaudeLimitHit(context.Background(), bot, sessionLimitLine); err != nil {
		t.Fatalf("mark five-hour hit: %v", err)
	}
	if got := recordedBucket(t, q); got != "five_hour" {
		t.Fatalf("the five-hour hit must be recorded on the five-hour bucket, got %q", got)
	}
	if host.stamped != 1 || len(host.recorded) != 1 {
		t.Fatalf("the five-hour hit must be stamped and announced once: stamped=%d recorded=%d", host.stamped, len(host.recorded))
	}
}
