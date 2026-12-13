package turnctl

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('q','c','web','queued','pending','t');
`

func open(t *testing.T) *sql.DB {
	t.Helper()
	dir, _ := testdb.Fresh(t, seed)
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	return rw
}

func exec(t *testing.T, rw *sql.DB, stmt string) {
	t.Helper()
	if _, err := rw.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

func TestClaimIsFencedByRunAndAssignmentAndSettlesOnce(t *testing.T) {
	ctx := context.Background()
	rw := open(t)
	expect := func(got Outcome, err error, want Kind) {
		t.Helper()
		if err != nil || got.Kind != want {
			t.Fatalf("got %+v err %v, want %v", got, err, want)
		}
	}
	exec(t, rw, "UPDATE runs SET state='stopping'")
	out, err := ClaimQueued(ctx, rw, "q", "r")
	expect(out, err, Fenced)
	exec(t, rw, "UPDATE runs SET state='running'")
	out, err = ClaimQueued(ctx, rw, "q", "r")
	expect(out, err, Applied)
	out, err = ClaimQueued(ctx, rw, "q", "r")
	expect(out, err, Raced)
	out, err = ReturnToQueue(ctx, rw, "q", "next")
	expect(out, err, Applied)
	out, err = RetractQueued(ctx, rw, "q")
	expect(out, err, Applied)
	out, err = RetractQueued(ctx, rw, "q")
	expect(out, err, Raced)
	out, err = RetractQueued(ctx, rw, "nope")
	expect(out, err, Missing)
	if _, err := SetStatusOn(ctx, rw, "q", "failed", "queued", "x"); err == nil {
		t.Fatal("illegal edge must be refused")
	}
}
