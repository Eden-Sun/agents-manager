package quota

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const limitsSeed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1', '/r/p', 'r', 'remote1', '2026-12-05T09:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
VALUES ('b1', 'p1', 'codex-remote', 'codex', '[]', 0, 1, 'tok', 'user', '2026-12-05T09:00:00.000Z');
`

func TestBotHostsReadsEveryBotsHost(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, limitsSeed)
	var hosts map[string]string
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		hosts, err = BotHosts(context.Background(), q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if hosts["b1"] != "remote1" {
		t.Fatalf("hosts = %v", hosts)
	}
}
