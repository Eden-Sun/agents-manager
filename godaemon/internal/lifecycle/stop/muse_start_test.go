package stop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type stayingTrash struct {
	Trash
	botDir string
}

func (t stayingTrash) AttachmentsDir(bot ports.BotID) string { return filepath.Join(t.botDir, "att") }
func (t stayingTrash) BotDir(ports.BotID) (string, error)    { return t.botDir, nil }
func (stayingTrash) HandedOffTo(context.Context, ports.BotID) (*string, error) {
	return nil, nil
}
func (stayingTrash) MoveIn(context.Context, ports.BotID, TrashKind, string) (string, bool, error) {
	return "", false, errors.New("bots-trash is full")
}

func TestDeletedBotDirThatStaysDropsItsFinishedMuseStartFiles(t *testing.T) {
	e := newEnv(t)
	botDir := filepath.Join(t.TempDir(), "bots", "api")
	envDir := filepath.Join(botDir, muse.RunEnvDir)
	if err := os.MkdirAll(envDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"old", "last", "live"} {
		if err := os.WriteFile(filepath.Join(botDir, run+"-"+muse.HooksFile), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(envDir, run), []byte("AM_TOKEN=x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('old','api','stopped','unknown','2026-01-01T00:00:01Z')")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('last','api','exited','unknown','2026-01-01T00:00:02Z')")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('live','api','running','unknown','2026-01-01T00:00:03Z')")
	p := &Purger{Store: e.store, FS: localfs.New(), Trash: stayingTrash{botDir: botDir}, DataDir: t.TempDir()}
	if p.PurgeBotDir(bg, "api", localHost) {
		t.Fatal("a directory that could not be moved must not report as purged")
	}
	for _, gone := range []string{"old", "last"} {
		if _, err := os.Lstat(filepath.Join(botDir, gone+"-"+muse.HooksFile)); !os.IsNotExist(err) {
			t.Fatalf("finished run %s kept its hooks file after the bot was deleted: %v", gone, err)
		}
		if _, err := os.Lstat(filepath.Join(envDir, gone)); !os.IsNotExist(err) {
			t.Fatalf("finished run %s kept its env file after the bot was deleted: %v", gone, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(botDir, "live-"+muse.HooksFile)); err != nil {
		t.Fatalf("the running run's hooks file was touched: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(envDir, "live")); err != nil {
		t.Fatalf("the running run's env file was touched: %v", err)
	}
}
