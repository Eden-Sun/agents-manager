package lcaux

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func openTestCoreStore(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	return store
}

func readLifecycleFixture(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join("..", "..", "..", "..", "crates", "am-lifecycle", "src", "lifecycle", "fixtures", name)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	return string(raw)
}

func seedProjectBotConv(t *testing.T, store *db.CoreStore, projectID, projectPath, botID, botName, kind, managedBy string, parentBotID, herdrSession *string) string {
	t.Helper()
	ctx := context.Background()
	convID := "conv-" + botID
	now := "2026-10-02T08:00:00.000Z"
	err := store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO projects (id, path, label, host, created_at) VALUES (?, ?, ?, 'local', ?)`,
			projectID, projectPath, projectID, now,
		)
		if err != nil {
			return err
		}
		bot := db.NewBot(botID, projectID, botName, kind, "tok-"+botID, now)
		bot.ManagedBy = managedBy
		bot.ParentBotID = parentBotID
		bot.HerdrSession = herdrSession
		if err := db.Insert(ctx, q, &bot); err != nil {
			return err
		}
		conv := db.NewConversation(convID, botID, now)
		return db.Insert(ctx, q, &conv)
	})
	if err != nil {
		t.Fatalf("seedProjectBotConv: %v", err)
	}
	return convID
}

func strPtr(s string) *string {
	return &s
}
