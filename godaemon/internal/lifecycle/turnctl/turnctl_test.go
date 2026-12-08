package turnctl

import (
	"context"
	"database/sql"
	"os"
	"strings"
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

func TestGuardSQLMatchesRust(t *testing.T) {
	read := func(path string) string {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	grant := read("../../../../crates/am-lifecycle/src/lifecycle/relay_grant.rs")
	if !strings.Contains(grant, relayAllowedTemplate[:len(relayAllowedTemplate)-len("END)")]) {
		t.Fatal("relay_allowed_sql 與 Rust 不同")
	}
	fold := func(s string) string { return strings.Join(strings.Fields(strings.ReplaceAll(s, "\\\n", " ")), " ") }
	norm := func(goSQL, placeholder, rustName string) string {
		return fold(strings.ReplaceAll(goSQL, placeholder, rustName))
	}
	queue := fold(read("../../../../crates/am-lifecycle/src/lifecycle/queue.rs"))
	if !strings.Contains(queue, norm(ScheduledTurnAllowedSQL("§"), "§", "{turn_id}")) {
		t.Fatal("scheduled_turn_allowed_sql 與 Rust 不同")
	}
	rel := QueuedTurnGrantsOKSQL("§")
	head := rel[:strings.Index(rel, "AND NOT ")]
	if !strings.Contains(fold(grant), norm(head, "§", "{turn}")) {
		t.Fatal("queued_turn_grants_ok_sql 與 Rust 不同")
	}
}

func TestQueueShapesHaveExactlyOneWinnerPerRace(t *testing.T) {
	ctx := context.Background()
	rw := open(t)
	expect := func(got Outcome, err error, kind Kind, now string) {
		t.Helper()
		if err != nil || got.Kind != kind || got.Now != now {
			t.Fatalf("got %+v err %v, want %v %q", got, err, kind, now)
		}
	}
	row := func(id, want string) {
		t.Helper()
		var got string
		if err := rw.QueryRow("SELECT status||'/'||delivery||'/'||COALESCE(run_id,'-')||'/'||flush_retries||'/'||COALESCE(next_flush_at,'-') FROM turns WHERE id=?", id).Scan(&got); err != nil || got != want {
			t.Fatalf("turn %s = %s %v, want %s", id, got, err, want)
		}
	}
	out, err := ClaimQueued(ctx, rw, "q", "r")
	expect(out, err, Applied, "")
	out, err = RetractQueued(ctx, rw, "q")
	expect(out, err, Raced, "in_flight")
	row("q", "in_flight/pending/r/0/-")

	out, err = ReturnToQueue(ctx, rw, "q", "2099-01-01T00:00:00.000Z")
	expect(out, err, Applied, "")
	row("q", "queued/pending/-/1/2099-01-01T00:00:00.000Z")
	out, err = ReturnToQueue(ctx, rw, "q", "2099-01-01T00:00:00.000Z")
	expect(out, err, Raced, "queued")
	row("q", "queued/pending/-/1/2099-01-01T00:00:00.000Z")

	out, err = RetractQueued(ctx, rw, "q")
	expect(out, err, Applied, "")
	row("q", "failed/failed/-/1/-")
	var completed sql.NullString
	if err := rw.QueryRow("SELECT completed_at FROM turns WHERE id='q'").Scan(&completed); err != nil || !completed.Valid {
		t.Fatal("completed_at", completed, err)
	}
	out, err = ClaimQueued(ctx, rw, "q", "r")
	expect(out, err, Raced, "failed")
	out, err = RetractQueued(ctx, rw, "q")
	expect(out, err, Raced, "failed")

	exec(t, rw, "INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('q2','c','web','queued','pending','t')")
	exec(t, rw, "UPDATE runs SET state='exited'")
	out, err = ClaimQueued(ctx, rw, "q2", "r")
	if err != nil || out.Kind != Fenced {
		t.Fatal(out, err)
	}
	row("q2", "queued/pending/-/0/-")
}
