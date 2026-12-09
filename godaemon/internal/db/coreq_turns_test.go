package db

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func TestTurnWithOwnerAndActiveRunsForPane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	live := makeDataDir(t, schemaguard.PinnedVersion)
	cs, err := NewCoreStore(openShadowForTest(t, shadowCopyOf(t, live), live))
	if err != nil {
		t.Fatal(err)
	}
	err = cs.Write(ctx, func(q CoreConn) error {
		for _, stmt := range []string{
			"INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t')",
			"INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','h','t')",
			"INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t')",
			"INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r','b','running','idle','w1:p1','t')",
			"INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('u','c','r','web','completed','ok','t')",
		} {
			if _, err := q.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = cs.Read(func(q CoreConn) error {
		turn, owner, err := TurnWithOwner(ctx, q, "u")
		if err != nil || turn == nil || turn.ID != "u" || turn.Status != "completed" || owner != "b" {
			t.Fatalf("turn=%+v owner=%q err=%v", turn, owner, err)
		}
		if turn, _, err := TurnWithOwner(ctx, q, "missing"); turn != nil || err != nil {
			t.Fatalf("missing turn=%+v err=%v", turn, err)
		}
		for _, c := range []struct {
			host, session, fallback string
			want                    int
		}{{"local", "s", "s", 1}, {"local", "s", "other", 0}, {"mac2", "s", "s", 0}} {
			runs, err := ActiveRunsForPane(ctx, q, c.host, "w1:p1", c.session, c.fallback)
			if err != nil || len(runs) != c.want {
				t.Fatalf("%+v: runs=%d err=%v", c, len(runs), err)
			}
		}
		return nil
	})
}
