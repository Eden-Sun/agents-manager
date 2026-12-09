package quota

import (
	"context"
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

func TestHeldCodexBotsAreReadFromTheDatabaseAndTheMemoryAndSkipDeletedBots(t *testing.T) {
	store, _ := testdb.ShadowStore(t, heldSeed)
	none := func(string) bool { return false }

	got, err := HeldCodexBots(context.Background(), store, none)
	if err != nil {
		t.Fatal(err)
	}
	if g := ids(got); len(g) != 1 || !g["b1"] {
		t.Fatalf("db holds = %v, want only b1 (b3 is deleted)", g)
	}

	got, err = HeldCodexBots(context.Background(), store, func(id string) bool { return id == "b2" })
	if err != nil {
		t.Fatal(err)
	}
	if g := ids(got); len(g) != 2 || !g["b1"] || !g["b2"] {
		t.Fatalf("db+memory holds = %v, want b1 and b2", g)
	}
}

func TestHeldCodexBotsReportAFailedRead(t *testing.T) {
	if _, err := HeldCodexBots(context.Background(), unreadableCore{}, func(string) bool { return false }); err == nil {
		t.Fatal("unreadable database: want an error")
	}
}
