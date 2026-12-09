package db

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func seedCoreq2Bots(ctx context.Context, t *testing.T, q CoreConn) {
	t.Helper()
	if err := Insert(ctx, q, &Project{ID: "p1", Path: "/x", Label: "x", Host: "local", CreatedAt: "t0", Mode: "parent_child", ExecutorPoolJSON: "{}", RolePolicyJSON: "{}", ExecutorGrantsJSON: "[]", SpecialistDispatch: 1}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b1", "b2", "b3"} {
		b := NewBot(id, "p1", id, "claude", "h-"+id, "t0")
		if err := Insert(ctx, q, &b); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []Conversation{NewConversation("c1", "b1", "t0"), NewConversation("c2", "b2", "t0")} {
		if err := Insert(ctx, q, &c); err != nil {
			t.Fatal(err)
		}
	}
}

func insertRun(ctx context.Context, t *testing.T, q CoreConn, id, botID, state string) {
	t.Helper()
	r := NewRun(id, botID, state, "t0")
	if err := Insert(ctx, q, &r); err != nil {
		t.Fatal(err)
	}
}

func insertTurn(ctx context.Context, t *testing.T, q CoreConn, id, convID, status, queueClass, createdAt string, runID *string) {
	t.Helper()
	tu := NewTurn(id, convID, "web", status, createdAt)
	tu.QueueClass = queueClass
	tu.RunID = runID
	if err := Insert(ctx, q, &tu); err != nil {
		t.Fatal(err)
	}
}

func TestActiveRunsAndInFlightTurnFollowTheStateFilters(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cs, err := NewCoreStore(openShadowForTest(t, shadowCopyOf(t, live), live))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = cs.Write(ctx, func(q CoreConn) error {
		seedCoreq2Bots(ctx, t, q)
		insertRun(ctx, t, q, "r1", "b1", "running")
		insertRun(ctx, t, q, "r2", "b2", "stopping")
		insertRun(ctx, t, q, "r3", "b3", "stopped")
		insertRun(ctx, t, q, "r4", "b3", "starting")
		r1 := strPtr("r1")
		insertTurn(ctx, t, q, "t1", "c1", "in_flight", "user", "t1", r1)
		insertTurn(ctx, t, q, "t2", "c1", "completed", "user", "t0", r1)

		runs, err := AllActiveRuns(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, r := range runs {
			got[r.ID] = true
		}
		if len(runs) != 3 || !got["r1"] || !got["r2"] || !got["r4"] || got["r3"] {
			t.Fatalf("active runs = %v, want r1 r2 r4", got)
		}

		turn, err := InFlightTurn(ctx, q, "r1")
		if err != nil || turn == nil || turn.ID != "t1" {
			t.Fatalf("in-flight turn of r1 = %#v err=%v, want t1", turn, err)
		}
		none, err := InFlightTurn(ctx, q, "r3")
		if err != nil || none != nil {
			t.Fatalf("a run without an in-flight turn must be (nil, nil): %#v err=%v", none, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestQueuedTurnOrdersUserThenRelayThenDaemon(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cs, err := NewCoreStore(openShadowForTest(t, shadowCopyOf(t, live), live))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = cs.Write(ctx, func(q CoreConn) error {
		seedCoreq2Bots(ctx, t, q)
		insertTurn(ctx, t, q, "d-early", "c1", "queued", "daemon", "t0", nil)
		insertTurn(ctx, t, q, "r-early", "c1", "queued", "relay", "t0", nil)
		insertTurn(ctx, t, q, "u-late", "c1", "queued", "user", "t9", nil)

		want := []string{"u-late", "r-early", "d-early"}
		for _, id := range want {
			got, err := QueuedTurn(ctx, q, "c1")
			if err != nil || got == nil || got.ID != id {
				t.Fatalf("next queued turn = %#v err=%v, want %s", got, err, id)
			}
			if ok, err := Remove[Turn](ctx, q, id); err != nil || !ok {
				t.Fatalf("drop %s from the queue: ok=%v err=%v", id, ok, err)
			}
		}
		none, err := QueuedTurn(ctx, q, "c1")
		if err != nil || none != nil {
			t.Fatalf("an empty queue must be (nil, nil): %#v err=%v", none, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestQueuedTurnForBotJoinsThroughConversations(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cs, err := NewCoreStore(openShadowForTest(t, shadowCopyOf(t, live), live))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = cs.Write(ctx, func(q CoreConn) error {
		seedCoreq2Bots(ctx, t, q)
		insertTurn(ctx, t, q, "other-bot", "c2", "queued", "user", "t0", nil)
		insertTurn(ctx, t, q, "mine-relay", "c1", "queued", "relay", "t0", nil)
		insertTurn(ctx, t, q, "mine-user", "c1", "queued", "user", "t9", nil)

		got, err := QueuedTurnForBot(ctx, q, "b1")
		if err != nil || got == nil || got.ID != "mine-user" {
			t.Fatalf("queued turn for b1 = %#v err=%v, want mine-user", got, err)
		}
		none, err := QueuedTurnForBot(ctx, q, "b3")
		if err != nil || none != nil {
			t.Fatalf("a bot without queued turns must be (nil, nil): %#v err=%v", none, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestShareQueriesReadSharedBots(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cs, err := NewCoreStore(openShadowForTest(t, shadowCopyOf(t, live), live))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = cs.Write(ctx, func(q CoreConn) error {
		seedCoreq2Bots(ctx, t, q)
		for _, row := range []struct{ bot, profile, ws string }{{"b1", "restricted", "/ws/r"}, {"b2", "trusted", "/ws/t"}} {
			if _, err := q.ExecContext(ctx, "INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES (?,?,?,?)", row.bot, row.profile, row.ws, "t0"); err != nil {
				t.Fatal(err)
			}
		}

		if ws, err := ShareWorkspace(ctx, q, "b1"); err != nil || ws == nil || *ws != "/ws/r" {
			t.Fatalf("share workspace of b1 = %v err=%v", ws, err)
		}
		if ws, err := ShareWorkspace(ctx, q, "b3"); err != nil || ws != nil {
			t.Fatalf("share workspace of a plain bot must be nil: %v err=%v", ws, err)
		}
		for bot, want := range map[string]bool{"b1": true, "b2": true, "b3": false} {
			got, err := IsShareBot(ctx, q, bot)
			if err != nil || got != want {
				t.Fatalf("IsShareBot(%s) = %v err=%v, want %v", bot, got, err, want)
			}
		}
		if ws, err := CagedWorkspace(ctx, q, "b1"); err != nil || ws == nil || *ws != "/ws/r" {
			t.Fatalf("caged workspace of the restricted b1 = %v err=%v", ws, err)
		}
		if ws, err := CagedWorkspace(ctx, q, "b2"); err != nil || ws != nil {
			t.Fatalf("a trusted share bot must not be caged: %v err=%v", ws, err)
		}
		for bot, want := range map[string]bool{"b1": true, "b2": false, "b3": false} {
			got, err := IsCaged(ctx, q, bot)
			if err != nil || got != want {
				t.Fatalf("IsCaged(%s) = %v err=%v, want %v", bot, got, err, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProjectByIDReadsTheRowOrNil(t *testing.T) {
	t.Parallel()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cs, err := NewCoreStore(openShadowForTest(t, shadowCopyOf(t, live), live))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = cs.Write(ctx, func(q CoreConn) error {
		seedCoreq2Bots(ctx, t, q)
		p, err := ProjectByID(ctx, q, "p1")
		if err != nil || p == nil || p.Label != "x" || p.Host != "local" || p.SpecialistDispatch != 1 || p.RolePolicyJSON != "{}" {
			t.Fatalf("project p1 = %#v err=%v", p, err)
		}
		missing, err := ProjectByID(ctx, q, "nope")
		if err != nil || missing != nil {
			t.Fatalf("a missing project must be (nil, nil): %#v err=%v", missing, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
