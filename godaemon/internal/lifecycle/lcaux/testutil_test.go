package lcaux

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func openTestCoreStore(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, seed)
	_ = ro.Close()
	shadowDir := t.TempDir()
	shadowPath := filepath.Join(shadowDir, "shadow.sqlite3")
	copyFile(t, db.Path(liveDir), shadowPath)
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatalf("OpenShadowRW: %v", err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	store, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatalf("NewCoreStore: %v", err)
	}
	return store
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("open %s: %v", src, err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close %s: %v", dst, err)
	}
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
