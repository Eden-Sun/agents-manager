package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func liveFixture(t *testing.T) options {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir, _ := testdb.Fresh(t, "")
	t.Setenv("AM_DATA_DIR", dir)
	if err := os.WriteFile(config.PathIn(dir), []byte("[server]\nlisten='127.0.0.1:45678'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return options{live: true, dataDir: dir, mode: ports.ModeLive, serveAPI: true, port: 45678, exe: "/test/agents-managerd-go", state: appstate.New("")}
}
func TestLiveCoreAssembly(t *testing.T) {
	opts := liveFixture(t)
	lock, err := os.OpenFile(filepath.Join(opts.dataDir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	flock := func() error { return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
	if err := flock(); err != nil {
		t.Fatal(err)
	}
	if c, err := buildCore(opts); err == nil {
		c.shutdown(nil)
		t.Fatal("ignored Rust lock")
	}
	if _, err := os.Stat(filepath.Join(opts.dataDir, "ui-token")); !os.IsNotExist(err) {
		t.Fatal("modified locked directory")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	c, err := buildCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	if flock() == nil {
		t.Error("Rust can take lock during live run")
	}
	if c.state.Startup.IsReady() || c.rt.Mode != ports.ModeLive || db.IsShadow(c.conn) || deps.Current().DB != c.conn || !deps.Current().Standalone || deps.Current().Refuse != nil {
		t.Error("incorrect live assembly")
	}
	if _, err := c.conn.Exec("UPDATE bots SET cwd=cwd WHERE 0"); err != nil {
		t.Error(err)
	}
	if _, err := db.NewCoreStore(c.conn); err == nil {
		t.Error("shadow store accepted live pool")
	}
	if left := c.shutdown(nil); len(left) != 0 {
		t.Error(left)
	}
	if err := flock(); err != nil {
		t.Fatal(err)
	}
}
