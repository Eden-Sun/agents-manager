package turnerror_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type fakeQuotaAccess struct {
	snaps map[ports.QuotaKey]*ports.QuotaSnapshot
}

func (f *fakeQuotaAccess) ResolveKey(_ context.Context, host, provider string, identity *string) (ports.QuotaKey, error) {
	key := provider + ":" + host
	if identity != nil {
		key += ":" + *identity
	}
	return ports.QuotaKey(key), nil
}

func (f *fakeQuotaAccess) Snapshot(_ context.Context, key ports.QuotaKey) (*ports.QuotaSnapshot, error) {
	return f.snaps[key], nil
}

func (f *fakeQuotaAccess) StoreSnapshot(_ context.Context, key ports.QuotaKey, snapshot ports.QuotaSnapshot) error {
	cp := snapshot
	f.snaps[key] = &cp
	return nil
}

type fakeLimitHost struct {
	stampErr error
	stamped  int
}

func (h *fakeLimitHost) NoFiveHour(ports.QuotaKey) bool { return false }
func (h *fakeLimitHost) StampQueued(context.Context, ports.BotID, *string, quota.LimitHit) error {
	h.stamped++
	return h.stampErr
}
func (h *fakeLimitHost) NextResetForBot(context.Context, db.Bot) *string { return nil }
func (h *fakeLimitHost) HostUTCOffsetSecs(ports.HostID) (int32, bool)    { return 0, false }
func (h *fakeLimitHost) ClaudeLimitRecorded(context.Context, db.Bot, quota.LimitHit) {
}

const limitLine = "You've hit your usage limit · resets 5pm"

func owedMarker(t *testing.T, host *fakeLimitHost) (*turnerror.Marker, world, db.Bot) {
	t.Helper()
	w := newWorld(t, "claude", "", inFlight)
	w.exec("UPDATE bots SET identity='cc-a' WHERE id='b1'")
	clock := portstest.NewFakeClock(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC).UnixMilli())
	m := turnerror.NewMarker(turnerror.MarkerDeps{
		DB:     w.store,
		Clock:  clock,
		Quotas: &fakeQuotaAccess{snaps: map[ports.QuotaKey]*ports.QuotaSnapshot{}},
		Host:   host,
	})
	bot := db.Bot{ID: "b1", Kind: "claude", Identity: ptrStr("cc-a")}
	return m, w, bot
}

func ptrStr(s string) *string { return &s }

func TestALimitHitThatCannotBeStampedIsOwedUntilItRecords(t *testing.T) {
	host := &fakeLimitHost{stampErr: errors.New("cannot write quota_hold")}
	m, _, bot := owedMarker(t, host)
	ctx := context.Background()
	if err := m.MarkClaudeLimitHit(ctx, bot, limitLine); err == nil {
		t.Fatal("stamping failure must surface as an error")
	}
	if hit := m.OwedLimitHit(ctx, bot, ptrStr("cc-a")); hit == nil {
		t.Fatal("an unrecorded limit hit is owed and must block the bot identity")
	}
	if hit := m.OwedLimitHit(ctx, bot, ptrStr("cc-b")); hit != nil {
		t.Fatal("the owed hit belongs to identity a, not b")
	}
	host.stampErr = nil
	if hit := m.OwedLimitHit(ctx, bot, ptrStr("cc-a")); hit != nil {
		t.Fatalf("once recorded the owed hit settles, got %+v", hit)
	}
}
