package sessionpaused

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestForcedMarkKeepsFirstStatusAndOnlyTheLatestEpochRetires(t *testing.T) {
	tr, label := New(), "agy"
	tr.RecordForced("r", "idle", &label)
	_, first, _ := tr.Forced("r")
	tr.RecordForced("r", "blocked", nil)
	prev, second, ok := tr.Forced("r")
	if !ok || prev != "idle" || second == first || tr.AgyLabel("r") != nil {
		t.Fatal(prev, first, second, ok)
	}
	tr.Retire("r", first)
	if !tr.IsForced("r") {
		t.Fatal("stale epoch must not retire")
	}
	tr.Retire("r", second)
	if tr.IsForced("r") {
		t.Fatal("retired")
	}
}

func TestForgetEndedDropsOnlyRunsThatAreGoneOrEnded(t *testing.T) {
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('a','p','a','claude','h1','t'),('b','p','b','claude','h2','t'),('c','p','c','claude','h3','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('live','a','running','idle','t'),('ended','b','stopped','idle','t'),('listed','c','stopped','idle','t');
`)
	tr := New()
	for _, id := range []string{"live", "ended", "listed", "gone"} {
		tr.RecordForced(id, "idle", nil)
	}
	tr.ForgetEnded(context.Background(), store, []db.Run{{ID: "listed"}})
	for id, kept := range map[string]bool{"live": true, "ended": false, "listed": true, "gone": false} {
		if tr.IsForced(id) != kept {
			t.Errorf("%s forced = %v", id, !kept)
		}
	}
}
