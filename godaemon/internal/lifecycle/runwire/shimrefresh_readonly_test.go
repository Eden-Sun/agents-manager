package runwire

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAShimThatCannotBeReplacedIsReportedOnceAndReplacedOnceWritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions, so a read-only bin cannot be set up as root; run as a normal user")
	}
	conn := shimReportHandle(t)
	store, err := db.NewCoreStore(conn)
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	bin := filepath.Join(data, "bots", "b-norm", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	herdr := filepath.Join(bin, "herdr")
	if err := os.WriteFile(herdr, []byte("old herdr\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bin, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bin, 0o755) })
	b := &Base{RT: &ports.RuntimeSet{LocalFS: localfs.New()}, Store: store, DataDir: data}
	ctx := context.Background()
	key := "bot_shim_stale:b-norm/herdr:" + fnv1a12([]byte(herdrContent(t)))

	if err := b.RefreshShims(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(herdr); err != nil || string(got) != "old herdr\n" {
		t.Fatalf("the unreplaceable shim changed: %q, %v", got, err)
	}
	if rows := inboxRows(t, conn, key); len(rows) != 1 {
		t.Fatalf("inbox rows for %s = %d after the first refresh, want 1", key, len(rows))
	}

	if err := b.RefreshShims(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := inboxRows(t, conn, key); len(rows) != 1 {
		t.Fatalf("inbox rows for %s = %d after a second refresh, want still 1", key, len(rows))
	}

	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := b.RefreshShims(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(herdr); err != nil || string(got) != herdrContent(t) {
		t.Fatalf("after the bin became writable the shim is %q, %v; want the current version", got, err)
	}
	if rows := inboxRows(t, conn, key); len(rows) != 1 {
		t.Fatalf("inbox rows = %d after the shim was replaced, want the earlier report to remain once", len(rows))
	}
}
