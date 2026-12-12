package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestLiveDatabaseStartsFreshAndRepairsOnlyOnLiveReopen(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AM_DATA_DIR", dir)
	if err := os.WriteFile(config.PathIn(dir), []byte("[server]\nlisten='127.0.0.1:45678'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *core {
		t.Helper()
		c, err := buildCoreForTest(t, options{live: true, mode: ports.ModeLive, dataDir: dir, serveAPI: true, port: 45678, exe: "/test/agents-managerd-go", state: appstate.New("")})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := open()
	_, err := c.conn.Exec("INSERT INTO bot_reads(bot_id, read_at) VALUES('test','2024-01-01T08:00:00+08:00')")
	c.shutdown(nil)
	if err != nil {
		t.Fatal(err)
	}
	c = open()
	defer c.shutdown(nil)
	w, err := db.SharedRW(dir)
	if err != nil || w != c.conn || w.Stats().MaxOpenConnections != db.LiveMaxConns || db.IsShadow(w) {
		t.Fatalf("live writer mismatch: %v", err)
	}
	var stamp string
	if err := w.QueryRow("SELECT read_at FROM bot_reads WHERE bot_id='test'").Scan(&stamp); err != nil || stamp != "2024-01-01T00:00:00.000Z" {
		t.Fatalf("read_at=%q err=%v", stamp, err)
	}
}

func TestShadowDatabaseSkipsLiveRepairsAndOutboundCalls(t *testing.T) {
	isolateShadowTestEnv(t)
	opts := shadowOptions(t)
	seed, err := db.OpenRW(filepath.Dir(opts.shadowDB))
	if err != nil {
		t.Fatal(err)
	}
	_, err = seed.Exec("INSERT INTO bot_reads(bot_id, read_at) VALUES('test','2024-01-01T08:00:00+08:00')")
	seed.Close()
	if err != nil {
		t.Fatal(err)
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	var stamp string
	if err := c.conn.QueryRow("SELECT read_at FROM bot_reads WHERE bot_id='test'").Scan(&stamp); err != nil || stamp != "2024-01-01T08:00:00+08:00" {
		t.Fatalf("shadow read_at=%q err=%v", stamp, err)
	}
	if !db.IsShadow(c.conn) || c.deny.Calls() != 0 {
		t.Fatalf("shadow=%t calls=%d", db.IsShadow(c.conn), c.deny.Calls())
	}
}
