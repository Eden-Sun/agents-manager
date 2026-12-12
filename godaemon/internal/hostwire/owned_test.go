package hostwire

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const ownedSeed = `
INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'patrol-bot', 'agm-proj', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
INSERT INTO supervisor_roles (role, bot_id, project_id, created_at, updated_at) VALUES ('responder', 'resp-bot', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
`

func TestSupervisorOwnedCoversPatrolResponderTheirChildrenAndTheirProjectLikeRust(t *testing.T) {
	store, _ := testdb.ShadowStore(t, ownedSeed)
	owned, err := SupervisorOwned{Store: store}.LoadOwned(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	child := "resp-bot"
	for _, b := range []db.Bot{{ID: "patrol-bot", ProjectID: "x"}, {ID: "resp-bot", ProjectID: "x"}, {ID: "c", ProjectID: "x", ParentBotID: &child}, {ID: "d", ProjectID: "agm-proj"}} {
		if !owned.Owns(b) {
			t.Fatalf("%s must be owned", b.ID)
		}
	}
	if owned.Owns(db.Bot{ID: "other", ProjectID: ""}) {
		t.Fatal("an empty project id from a role row must not own bots without a project")
	}
}

func TestSupervisorOwnedAlertDedupesPerSubjectAndHourLikeRust(t *testing.T) {
	store, _ := testdb.ShadowStore(t, "")
	o := SupervisorOwned{Store: store, Now: func() string { return "2026-12-10T14:05:00Z" }}
	ctx := context.Background()
	o.OpsAlert(ctx, "supervisor_bot_removal_refused", "bot:a\n", "d")
	o.OpsAlert(ctx, "supervisor_bot_removal_refused", "bot:a\n", "d")
	o.OpsAlert(ctx, "supervisor_bot_removal_refused", "bot:b", "d")
	var keys []string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT event_key FROM supervisor_inbox WHERE kind = 'ops_alert' ORDER BY event_key")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			keys = append(keys, k)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"ops_alert:daemon:supervisor_bot_removal_refused:bota:2026-12-10T14", "ops_alert:daemon:supervisor_bot_removal_refused:botb:2026-12-10T14"}
	if len(keys) != 2 || keys[0] != want[0] || keys[1] != want[1] {
		t.Fatalf("keys = %v", keys)
	}
}
