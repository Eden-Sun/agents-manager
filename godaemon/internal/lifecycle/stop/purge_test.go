package stop

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type listTrash struct {
	Trash
	moved []string
}

func (t *listTrash) MoveIn(_ context.Context, bot ports.BotID, kind TrashKind, _ string) (string, bool, error) {
	t.moved = append(t.moved, bot+":"+string(kind))
	return "", true, nil
}
func (t *listTrash) HandedOffTo(context.Context, ports.BotID) (*string, error) { return nil, nil }
func (t *listTrash) GC(context.Context)                                        {}

func TestOnlyDeletedBotsWithoutALiveRunLoseTheirDirectory(t *testing.T) {
	e := newEnv(t)
	data := t.TempDir()
	for _, id := range []string{"b", "api", "unknown"} {
		if err := os.MkdirAll(filepath.Join(data, "bots", id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	trash := &listTrash{}
	p := &Purger{Store: e.store, FS: localfs.New(), Trash: trash, DataDir: data}
	if p.PurgeDeletedBotDirs(bg) != 0 {
		t.Fatal("live bots keep their directories")
	}
	e.exec("UPDATE bots SET deleted_at='2026'")
	if n := p.PurgeDeletedBotDirs(bg); n != 1 || !slices.Equal(trash.moved, []string{"api:"}) {
		t.Fatal("the bot with a live run keeps its directory", n, trash.moved)
	}
}
