package quota

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestTheClaimIsTakenOnceAndATerminalRowCannotBeClaimedAgain(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, "")
	ctx := context.Background()
	now := tm(t, "2026-12-05T10:00:20.000Z")
	key := "kick-test-key"
	resets := kickReset
	claim := func(prev int64, at time.Time, label string) bool {
		t.Helper()
		var ok bool
		if err := store.Write(ctx, func(q db.CoreConn) error {
			var err error
			ok, err = ClaimKickstart(ctx, q, key, resets, prev, at)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		return ok
	}
	if !claim(0, now, "first") {
		t.Fatal("first claim must succeed")
	}
	if claim(0, now, "second") {
		t.Fatal("same attempt count must not claim twice")
	}
	if !claim(1, now.Add(KickRetry), "retry") {
		t.Fatal("a retry must claim")
	}
	settle := func(state string, at time.Time) {
		t.Helper()
		if err := store.Write(ctx, func(q db.CoreConn) error {
			return SettleKickstart(ctx, q, key, resets, state, nil, at)
		}); err != nil {
			t.Fatal(err)
		}
	}
	settle("done", now)
	if claim(2, now.Add(KickRetry*2), "after done") {
		t.Fatal("a done row must never be claimed")
	}
	var stored *KickRow
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		stored, err = LoadKickRow(ctx, q, key, resets)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if stored == nil || stored.State != "done" || stored.Attempts != 2 {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestPruneKeepsRowsNewerThanThirtyDays(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, "")
	ctx := context.Background()
	now := tm(t, "2026-12-05T10:00:00.000Z")
	old := tm(t, "2026-10-01T10:00:00.000Z")
	fresh := tm(t, "2026-11-20T10:00:00.000Z")
	if err := store.Write(ctx, func(q db.CoreConn) error {
		if ok, err := ClaimKickstart(ctx, q, "old", "r", 0, old); err != nil || !ok {
			t.Fatalf("claim old: %v %v", ok, err)
		}
		if ok, err := ClaimKickstart(ctx, q, "fresh", "r", 0, fresh); err != nil || !ok {
			t.Fatalf("claim fresh: %v %v", ok, err)
		}
		return PruneKickstarts(ctx, q, now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(func(q db.CoreConn) error {
		if r, _ := LoadKickRow(ctx, q, "old", "r"); r != nil {
			t.Fatal("row older than 30 days must be pruned")
		}
		if r, _ := LoadKickRow(ctx, q, "fresh", "r"); r == nil {
			t.Fatal("row newer than 30 days must stay")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSettleRecordsTheErrorAndLoadRowMissingIsNone(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, "")
	ctx := context.Background()
	now := tm(t, "2026-12-05T10:00:20.000Z")
	msg := "timeout"
	if err := store.Write(ctx, func(q db.CoreConn) error {
		if _, err := ClaimKickstart(ctx, q, "k", "r", 0, now); err != nil {
			return err
		}
		return SettleKickstart(ctx, q, "k", "r", "failed", &msg, now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(func(q db.CoreConn) error {
		r, err := LoadKickRow(ctx, q, "k", "r")
		if err != nil || r == nil || r.State != "failed" {
			t.Fatalf("row = %+v err=%v", r, err)
		}
		missing, err := LoadKickRow(ctx, q, "nope", "r")
		if err != nil || missing != nil {
			t.Fatalf("missing = %+v err=%v", missing, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
