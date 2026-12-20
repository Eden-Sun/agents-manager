package herdrshim

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestShimInstallSkippedWritesNothing(t *testing.T) {
	old := shimsSkipped
	shimsSkipped = true
	defer func() { shimsSkipped = old }()
	bot := t.TempDir()
	dir, err := InstallLocal(context.Background(), localfs.New(), bot, []string{NameHerdr, NameAgm, NameCargo})
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(bot, "bin") {
		t.Errorf("dir = %q, want %q", dir, filepath.Join(bot, "bin"))
	}
	if _, err := os.Stat(filepath.Join(bot, "bin")); !os.IsNotExist(err) {
		t.Errorf("bin dir exists after skipped install, stat err = %v", err)
	}
	changed := RefreshAll(context.Background(), localfs.New(), bot)
	if len(changed.Changed) != 0 || len(changed.Failed) != 0 {
		t.Errorf("RefreshAll = %+v, want empty", changed)
	}
	if _, err := InstallLocal(context.Background(), localfs.New(), bot, []string{"nope"}); err == nil {
		t.Error("unknown shim name accepted while skipped")
	}
}
