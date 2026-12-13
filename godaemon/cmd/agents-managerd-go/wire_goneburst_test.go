package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func goneBurstAlerts(t *testing.T, c *core) int {
	t.Helper()
	n := 0
	if err := c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT count(*) FROM supervisor_inbox WHERE kind = 'ops_alert' AND json_extract(payload_json, '$.reason') = 'agents_gone_burst'")
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			err = rows.Scan(&n)
		}
		return errors.Join(err, rows.Err())
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestThreeAgentsGoneAtOnceRaiseTheGoneBurstAlert(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := db.WithWriteTxBudget(context.Background(), c.bgWait)
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p','one','claude','h1','t'), ('b2','p','two','claude','h2','t'), ('b3','p','three','claude','h3','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r1','b1','running','idle','2026-01-01T00:00:00.000Z'), ('r2','b2','running','idle','2026-01-01T00:00:00.000Z'), ('r3','b3','running','idle','2026-01-01T00:00:00.000Z');`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if c.lcSend.peers.RunExited == nil {
		t.Fatal("the send peers must hand run exits to gone burst")
	}
	for _, run := range []string{"r1", "r2", "r3"} {
		if _, proof := c.lcSend.send.Queue.MarkRunExited(ctx, run, "pane exited"); proof == nil {
			t.Fatalf("run %s was not exited", run)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for goneBurstAlerts(t, c) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("three bots gone on one host within the window must queue an agents_gone_burst ops_alert")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := goneBurstAlerts(t, c); n != 1 {
		t.Fatalf("one wave, one alert: %d", n)
	}
}

func TestStoppedRunsDoNotRaiseTheGoneBurstAlert(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := db.WithWriteTxBudget(context.Background(), c.bgWait)
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p','one','claude','h1','t'), ('b2','p','two','claude','h2','t'), ('b3','p','three','claude','h3','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r1','b1','stopping','idle','2026-01-01T00:00:00.000Z'), ('r2','b2','stopping','idle','2026-01-01T00:00:00.000Z'), ('r3','b3','stopping','idle','2026-01-01T00:00:00.000Z');`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"r1", "r2", "r3"} {
		if _, proof := c.lcSend.send.Queue.MarkRunExited(ctx, run, "pane exited"); proof == nil || !proof.FromStopping {
			t.Fatalf("run %s: %+v", run, proof)
		}
	}
	c.state.Background.WaitFor(5 * time.Second)
	if n := goneBurstAlerts(t, c); n != 0 {
		t.Fatalf("exits out of stopping are stop/restart, not a burst: %d", n)
	}
}
