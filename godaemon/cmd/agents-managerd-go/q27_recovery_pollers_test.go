package main

import (
	"database/sql"
	"slices"
	"testing"
)

func TestStartupRecoveryKeepsAnOwnedProgressPollerAndAdoptsAnOrphan(t *testing.T) {
	c := shadowCore(t, nil)
	t.Cleanup(func() { c.shutdown(nil) })
	seedTurnBot(t, c, `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('orphan-bot','p','orphan','claude','fixture-hook','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('orphan-conversation','orphan-bot','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('orphan-run','orphan-bot','running','idle','2000-01-01T00:00:00.000Z');
UPDATE runs SET started_at='2000-01-01T00:00:00.000Z' WHERE id='r';
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, auto_resend, created_at) VALUES
  ('owned-turn','c','r','web','in_flight','pending',1,'2000-01-01T00:00:00.000Z'),
  ('orphan-turn','orphan-conversation','orphan-run','web','in_flight','pending',1,'2000-01-01T00:00:00.000Z');
`)
	pollers := c.lcRun.peers.Poller().Pollers()
	original, generation := pollers.Replace("r")
	t.Cleanup(func() { pollers.Finish("r", generation) })

	i := slices.IndexFunc(c.recover, func(s step) bool { return s.name == "rearm progress" })
	if i < 0 {
		t.Fatal("rearm progress startup step is missing")
	}
	if err := c.recover[i].run(t.Context()); err != nil {
		t.Fatal(err)
	}

	if original.Err() != nil || !pollers.Has("r") {
		t.Errorf("startup replaced or stopped the original progress poller: %v", original.Err())
	}
	if !pollers.Has("orphan-run") {
		t.Error("startup did not arm a progress poller for the orphan")
	}
	for _, tc := range []struct {
		id, delivery string
		resend       int
		delivered    bool
	}{
		{"owned-turn", "pending", 1, false},
		{"orphan-turn", "unknown", 0, true},
	} {
		var status, delivery string
		var resend int
		var delivered sql.NullString
		err := c.conn.QueryRowContext(t.Context(),
			"SELECT status, delivery, auto_resend, delivered_at FROM turns WHERE id = ?", tc.id).
			Scan(&status, &delivery, &resend, &delivered)
		if err != nil {
			t.Fatal(err)
		}
		if status != "in_flight" || delivery != tc.delivery || resend != tc.resend || delivered.Valid != tc.delivered {
			t.Errorf("%s after recovery = status %q, delivery %q, resend %d, delivered_at %v", tc.id, status, delivery, resend, delivered)
		}
	}
}
