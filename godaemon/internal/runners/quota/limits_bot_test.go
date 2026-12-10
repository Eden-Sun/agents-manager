package quota

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const botSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','mac_builder','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, identity) VALUES ('b1','p1','b1','codex','h1','t','co0');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','b2','codex','h2','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at, runtime_identity) VALUES ('r1','b1','running','idle','w1:p1','t','co1');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at, runtime_identity) VALUES ('r2','b2','running','idle','w2:p1','t','  ');
`

type fakeQuotas map[string]qm.Quota

func (f fakeQuotas) Get(key string) (qm.Quota, bool) {
	q, ok := f[key]
	return q, ok
}

type fakeCleared struct {
	keys  []string
	since time.Time
	hit   bool
}

func (f *fakeCleared) LimitClearedSince(keys []string, since time.Time) bool {
	f.keys, f.since = keys, since
	return f.hit
}

type identitiesStub struct{}

func (identitiesStub) IdentityForHost(_, name string) (qm.IdentityCfg, bool) {
	return qm.IdentityCfg{Name: name, Kind: "codex", Env: map[string]string{"CODEX_HOME": "/x/" + name}}, true
}

func (identitiesStub) HostToolsDetected(string) bool { return true }

func botsOf(t *testing.T, store *db.CoreStore) (db.Bot, db.Bot) {
	t.Helper()
	var b1, b2 db.Bot
	load := func(id string, dst *db.Bot) {
		err := store.Read(func(q db.CoreConn) error {
			return scanRow(context.Background(), q, "SELECT id, kind, identity FROM bots WHERE id = ?", []any{id}, &dst.ID, &dst.Kind, &dst.Identity)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	load("b1", &b1)
	load("b2", &b2)
	return b1, b2
}

func TestIdentityForRunPrefersTheRunThenTheBotAndTrimsBlanks(t *testing.T) {
	t.Parallel()
	bot := db.Bot{ID: "b1", Identity: sp(" co0 ")}
	run := &db.Run{RuntimeIdentity: sp("co1 ")}
	if got := IdentityForRun(bot, run); got == nil || *got != "co1" {
		t.Fatalf("run identity = %v, want co1", got)
	}
	if got := IdentityForRun(bot, nil); got == nil || *got != "co0" {
		t.Fatalf("no run: %v, want bot co0", got)
	}
	if got := IdentityForRun(bot, &db.Run{RuntimeIdentity: sp("  ")}); got != nil {
		t.Fatalf("blank run identity must mean none, got %v", *got)
	}
	if got := IdentityForRun(db.Bot{Identity: sp("   ")}, nil); got != nil {
		t.Fatalf("blank bot identity must mean none, got %v", *got)
	}
}

func TestBillingIdentityReadsTheActiveRun(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, botSeed)
	b1, b2 := botsOf(t, store)
	err := store.Read(func(q db.CoreConn) error {
		got, err := BillingIdentity(context.Background(), q, b1)
		if err != nil || got == nil || *got != "co1" {
			t.Fatalf("b1 billing = %v, %v; want co1", got, err)
		}
		got, err = BillingIdentity(context.Background(), q, b2)
		if err != nil || got != nil {
			t.Fatalf("b2 billing = %v, %v; want none (blank run, no bot identity)", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNextResetIsTheSoonestFutureResetOfTheBotsOwnKey(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, botSeed)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	at := func(h int) string { return now.Add(time.Duration(h) * time.Hour).Format("2006-01-02T15:04:05.000Z") }
	quotas := fakeQuotas{
		"mac_builder/codex:co1": {
			FiveHour: &qm.Window{ResetsAt: sp(at(3))},
			SevenDay: &qm.Window{ResetsAt: sp(at(1))},
		},
		"mac_builder/codex:co0": {
			FiveHour: &qm.Window{ResetsAt: sp(at(-1))},
		},
	}
	b1, b2 := botsOf(t, store)
	err := store.Read(func(q db.CoreConn) error {
		got, err := NextResetForBot(context.Background(), q, quotas, identitiesStub{}, b1, now)
		if err != nil || got == nil || *got != at(1) {
			t.Fatalf("b1 next reset = %v, %v; want %s (co1 is the run identity)", got, err, at(1))
		}
		got, err = NextResetForBot(context.Background(), q, quotas, identitiesStub{}, b2, now)
		if err != nil || got != nil {
			t.Fatalf("b2 next reset = %v, %v; want none (its key has no reading)", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLimitClearedSinceAsksTheBotsOwnKey(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, botSeed)
	b1, _ := botsOf(t, store)
	fc := &fakeCleared{hit: true}
	since := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	var got bool
	err := store.Read(func(q db.CoreConn) error {
		var err error
		got, err = LimitClearedSince(context.Background(), q, fc, identitiesStub{}, b1, since)
		return err
	})
	if err != nil || !got {
		t.Fatalf("LimitClearedSince = %v, %v", got, err)
	}
	if len(fc.keys) != 1 || fc.keys[0] != "mac_builder/codex:co1" || !fc.since.Equal(since) {
		t.Fatalf("asked keys=%v since=%v", fc.keys, fc.since)
	}
}
