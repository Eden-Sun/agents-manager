package turnerror

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','n','claude','h','1');
INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at, turn_error) VALUES ('r','b','running','working','ws','pane','a','s','2026-09-16T00:00:00.000Z','api_error');
`

func TestClearEmitsOnlyWhenAnErrorWasCleared(t *testing.T) {
	store, _ := testdb.ShadowStore(t, seed)
	ctx := context.Background()
	var emitted []ports.BotID
	emit := func(_ context.Context, b ports.BotID) { emitted = append(emitted, b) }
	if err := Clear(ctx, store, emit, "r", "b"); err != nil {
		t.Fatal(err)
	}
	if len(emitted) != 1 || emitted[0] != "b" {
		t.Fatal(emitted)
	}
	var left *string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT turn_error FROM runs WHERE id='r'")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&left)
	}); err != nil || left != nil {
		t.Fatal(left, err)
	}
	if err := Clear(ctx, store, emit, "r", "b"); err != nil || len(emitted) != 1 {
		t.Fatal("nothing to clear, no second emit", emitted, err)
	}
}

func TestClearSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/turn_error.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"`+sqlClear+`"`) {
		t.Fatal("turn_error.rs no longer has the clear SQL")
	}
}
