package db_test

import (
	"os"
	"runtime"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestSharedRWCloseAfterDataDirRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("removing the data dir of an open SQLite pool is not possible on Windows")
	}
	dir, _ := testdb.Fresh(t, "")
	w, err := db.SharedRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	again, err := db.SharedRW(dir)
	if err != nil || again != w {
		t.Fatalf("lookup after dir removal = %v %v, want the pooled handle", again, err)
	}
	db.CloseSharedRW(dir)
	if err := w.Ping(); err == nil {
		t.Fatal("pooled handle still open after close")
	}
	if _, err := db.SharedRW(dir); err == nil {
		t.Fatal("closed pool still registered after the dir was removed")
	}
}
