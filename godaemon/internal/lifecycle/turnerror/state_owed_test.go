package turnerror_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

func TestStateBatchShowsAnOwedHitWithoutRetryingUntilFiveSeconds(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t, "claude", "", inFlight)
	w.exec("UPDATE bots SET identity='fixture-account' WHERE id='b1'")
	bot := db.Bot{ID: "b1", Kind: "claude", Identity: ptrStr("fixture-account")}
	clock := portstest.NewFakeClock(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC).UnixMilli())
	host := &fakeLimitHost{stampErr: errors.New("quota hold not writable")}
	marker := turnerror.NewMarker(turnerror.MarkerDeps{
		DB: w.store, Clock: clock, Host: host,
		Quotas: &fakeQuotaAccess{snaps: map[ports.QuotaKey]*ports.QuotaSnapshot{}},
	})
	if err := marker.MarkClaudeLimitHit(ctx, bot, limitLine); err == nil || host.stamped != 1 {
		t.Fatalf("mark = %v, write attempts = %d", err, host.stamped)
	}
	d := rq.HoldDeps{DB: w.store, Owed: marker, Now: clock.Now,
		Quotas:     quota.NewStore(t.TempDir(), nil, nil, nil, nil),
		Identities: func(_ context.Context, _ string) []quota.IdentityCfg { return nil },
	}
	first := rq.LimitHitsForBots(ctx, d, []db.Bot{bot})
	if len(first) != 1 || first[0] == nil || host.stamped != 2 {
		t.Fatalf("first batch = %+v, attempts = %d", first, host.stamped)
	}
	host.stampErr = nil
	clock.Advance(4999 * time.Millisecond)
	second := rq.LimitHitsForBots(ctx, d, []db.Bot{bot})
	if !reflect.DeepEqual(second, first) || host.stamped != 2 {
		t.Fatalf("dampened batch = %+v, attempts = %d", second, host.stamped)
	}
	clock.Advance(time.Millisecond)
	rq.LimitHitsForBots(ctx, d, []db.Bot{bot})
	if host.stamped != 3 || marker.OwedLimitHit(ctx, bot, bot.Identity) != nil {
		t.Fatalf("owed hit was not settled at five seconds, attempts = %d", host.stamped)
	}
}
