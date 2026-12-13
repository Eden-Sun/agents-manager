package turnerror_test

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const codexCapacityLine = "Selected model is at capacity. Please try a different model."

func hostMarker(t *testing.T, kind string, host *fakeLimitHost) (*turnerror.Marker, *fakeQuotaAccess, world, db.Bot) {
	t.Helper()
	w := newWorld(t, kind, "", inFlight)
	w.exec("UPDATE bots SET identity='cc-a' WHERE id='b1'")
	clock := portstest.NewFakeClock(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC).UnixMilli())
	q := &fakeQuotaAccess{snaps: map[ports.QuotaKey]*ports.QuotaSnapshot{}}
	m := turnerror.NewMarker(turnerror.MarkerDeps{DB: w.store, Clock: clock, Quotas: q, Host: host})
	return m, q, w, db.Bot{ID: "b1", Kind: kind, Identity: ptrStr("cc-a")}
}

func runHostUnreadable(t *testing.T, kind, wantKey string, mark func(context.Context, *turnerror.Marker, db.Bot) error) {
	host := &fakeLimitHost{}
	m, q, w, bot := hostMarker(t, kind, host)
	ctx := context.Background()

	w.exec("ALTER TABLE projects RENAME TO projects_unreadable")
	if err := mark(ctx, m, bot); err == nil {
		t.Fatal("a hit whose host cannot be read must be an error")
	}
	if len(q.snaps) != 0 {
		t.Fatalf("no quota key may be written, got %v", q.snaps)
	}
	if host.stamped != 0 {
		t.Fatalf("StampQueued must not run, ran %d times", host.stamped)
	}
	if m.OwedLimitHit(ctx, bot, ptrStr("cc-a")) == nil {
		t.Fatal("the unreadable hit is owed and must block identity a")
	}
	if m.OwedLimitHit(ctx, bot, ptrStr("cc-b")) != nil {
		t.Fatal("the owed hit belongs to identity a, not b")
	}

	w.exec("ALTER TABLE projects_unreadable RENAME TO projects")
	if err := mark(ctx, m, bot); err != nil {
		t.Fatalf("once the host is readable the same hit records: %v", err)
	}
	if len(q.snaps) != 1 {
		t.Fatalf("exactly one key must be written, got %d", len(q.snaps))
	}
	snap, ok := q.snaps[ports.QuotaKey(wantKey)]
	if !ok || snap == nil || snap.LimitHit == nil {
		t.Fatalf("want a limit hit under %s, got %v", wantKey, q.snaps)
	}
	if host.stamped != 1 {
		t.Fatalf("StampQueued must run once, ran %d times", host.stamped)
	}
	if m.OwedLimitHit(ctx, bot, ptrStr("cc-a")) != nil {
		t.Fatal("the recorded hit settles the owed one")
	}
}

func TestAClaudeLimitHitWhoseHostCannotBeReadIsOwedThenRecordsOnceReadable(t *testing.T) {
	runHostUnreadable(t, "claude", "claude:local:cc-a", func(ctx context.Context, m *turnerror.Marker, bot db.Bot) error {
		return m.MarkClaudeLimitHit(ctx, bot, limitLine)
	})
}

func TestClaudeMetaAPILimitHitIsNeverRecorded(t *testing.T) {
	host := &fakeLimitHost{}
	m, q, w, bot := hostMarker(t, "muse-claude", host)
	bot.Model = ptrStr("muse-ember-1.1-api")
	if err := m.MarkClaudeLimitHit(context.Background(), bot, limitLine); err != nil {
		t.Fatal(err)
	}
	if len(q.snaps) != 0 || host.stamped != 0 {
		t.Fatalf("meta hit must not be recorded: snaps=%v stamped=%d", q.snaps, host.stamped)
	}
	_ = w
}

func TestACodexLimitHitWhoseHostCannotBeReadIsOwedThenRecordsOnceReadable(t *testing.T) {
	runHostUnreadable(t, "codex", "codex:local:cc-a", func(ctx context.Context, m *turnerror.Marker, bot db.Bot) error {
		return m.MarkCodexLimitHit(ctx, bot, codexCapacityLine)
	})
}
