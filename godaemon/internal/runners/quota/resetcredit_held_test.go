package quota

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const heldSeed = botSeed + `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('b3','p1','b3','codex','h3','t','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','b1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c3','b3','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at, quota_hold) VALUES ('t1','c1','web','queued','pending','派工','t','{}');
INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at, quota_hold) VALUES ('t3','c3','web','queued','pending','派工','t','{}');
`

func ids(bots []db.Bot) map[string]bool {
	out := map[string]bool{}
	for _, b := range bots {
		out[b.ID] = true
	}
	return out
}

type failingQueries struct {
	store  *db.CoreStore
	failOn string
}

type failingConn struct {
	db.CoreConn
	failOn string
}

func (f failingConn) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, f.failOn) {
		return nil, errors.New("no such table: " + f.failOn)
	}
	return f.CoreConn.QueryContext(ctx, query, args...)
}

func (f failingQueries) Read(fn func(db.CoreConn) error) error {
	return f.store.Read(func(q db.CoreConn) error { return fn(failingConn{CoreConn: q, failOn: f.failOn}) })
}

func TestHeldCodexBotsAreReadFromTheDatabaseAndTheMemoryAndSkipDeletedBots(t *testing.T) {
	store, _ := testdb.ShadowStore(t, heldSeed)
	logs := captureWarn(t)
	none := func(string) bool { return false }

	if g := ids(HeldCodexBots(context.Background(), store, none)); len(g) != 1 || !g["b1"] {
		t.Fatalf("db holds = %v, want only b1 (b3 is deleted)", g)
	}
	g := ids(HeldCodexBots(context.Background(), store, func(id string) bool { return id == "b2" }))
	if len(g) != 2 || !g["b1"] || !g["b2"] {
		t.Fatalf("db+memory holds = %v, want b1 and b2", g)
	}
	if logs.Len() != 0 {
		t.Fatalf("healthy read logged: %q", logs.String())
	}
}

func TestUnreadableHoldsFallBackToMemoryAndWarn(t *testing.T) {
	store, _ := testdb.ShadowStore(t, heldSeed)
	logs := captureWarn(t)

	got := ids(HeldCodexBots(context.Background(), failingQueries{store, "quota_hold"}, func(id string) bool { return id == "b2" }))
	if len(got) != 1 || !got["b2"] {
		t.Fatalf("holds = %v, want only b2 (memory); b1's DB hold is unreadable and not guessed", got)
	}
	if !strings.Contains(logs.String(), "quota holds") {
		t.Fatalf("log = %q, want the unreadable holds warned", logs.String())
	}
}

func TestUnreadableBotsReturnNothingAndWarnLikeRust(t *testing.T) {
	store, _ := testdb.ShadowStore(t, heldSeed)
	logs := captureWarn(t)

	if got := HeldCodexBots(context.Background(), failingQueries{store, "FROM bots WHERE kind"}, func(string) bool { return true }); len(got) != 0 {
		t.Fatalf("unreadable bots: got %v, want none (Rust returns an empty list)", ids(got))
	}
	if logs.Len() == 0 {
		t.Fatal("unreadable bots: want a warning")
	}
}

func TestAWholeReadFailureReturnsNothingAndWarns(t *testing.T) {
	logs := captureWarn(t)
	if got := HeldCodexBots(context.Background(), unreadableCore{}, func(string) bool { return true }); len(got) != 0 {
		t.Fatalf("unreadable database: got %v, want none", ids(got))
	}
	if logs.Len() == 0 {
		t.Fatal("unreadable database: want a warning")
	}
}
