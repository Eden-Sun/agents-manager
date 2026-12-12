package db

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func insertLiveProject(ctx context.Context, store *CoreStore, id string) error {
	return store.Write(ctx, func(q CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO projects(id,path,label,created_at) VALUES (?,?,?,'t')", id, "/"+id, "x")
		return err
	})
}

func finishWithin(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not finish within %s", what, d)
	}
}

func TestLiveReadAndWriteFinishWhileARowsIsStillOpen(t *testing.T) {
	dir := t.TempDir()
	conn, store, _ := livePool(t, dir)
	rows, err := conn.Query("SELECT 1 UNION ALL SELECT 2")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	finishWithin(t, 5*time.Second, "a read beside an open rows", func() {
		var v int
		if err := conn.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
			t.Error(err)
		}
	})
	finishWithin(t, 5*time.Second, "a write beside an open rows", func() {
		if err := insertLiveProject(t.Context(), store, "held"); err != nil {
			t.Error(err)
		}
	})
}

func TestLiveReleaseWaitsForAnInFlightWriteBeforeFreeingTheLock(t *testing.T) {
	dir := t.TempDir()
	_, store, release, err := OpenLiveCore(dir)
	if err != nil {
		t.Fatal(err)
	}
	inside := make(chan struct{})
	let := make(chan struct{})
	writeErr := make(chan error, 1)
	go func() {
		writeErr <- store.Write(t.Context(), func(q CoreConn) error {
			close(inside)
			<-let
			_, err := q.ExecContext(t.Context(), "INSERT INTO projects(id,path,label,created_at) VALUES ('drain','/drain','x','t')")
			return err
		})
	}()
	<-inside
	released := make(chan struct{})
	go func() {
		release()
		close(released)
	}()
	early := false
	select {
	case <-released:
		early = true
	case <-time.After(300 * time.Millisecond):
	}
	close(let)
	if err := <-writeErr; err != nil {
		t.Fatal(err)
	}
	if early {
		t.Fatal("release returned while a write transaction was still open")
	}
	finishWithin(t, 5*time.Second, "release", func() { <-released })
	reopened, _, reopen, err := OpenLiveCore(dir)
	if err != nil {
		t.Fatalf("daemon.lock not freed after release: %v", err)
	}
	t.Cleanup(reopen)
	var n int
	if err := reopened.QueryRow("SELECT count(*) FROM projects WHERE id='drain'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("in-flight write lost: n=%d err=%v", n, err)
	}
}

func TestLiveFiftyConcurrentReadersAndWritersNeverBusyAndLoseNothing(t *testing.T) {
	dir := t.TempDir()
	conn, store, _ := livePool(t, dir)
	const n = 50
	var wg sync.WaitGroup
	errs := make(chan error, 3*n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("p%02d", i)
		wg.Add(3)
		go func() {
			defer wg.Done()
			if err := insertLiveProject(t.Context(), store, id); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := conn.Exec("INSERT INTO projects(id,path,label,created_at) VALUES (?,?,?,'t')", "d"+id, "/d"+id, "x"); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			var c int
			if err := conn.QueryRow("SELECT count(*) FROM projects").Scan(&c); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	var c int
	if err := conn.QueryRow("SELECT count(*) FROM projects").Scan(&c); err != nil || c != 2*n {
		t.Fatalf("rows=%d want %d: %v", c, 2*n, err)
	}
}

func TestLiveWriteLaneIsUnpacedWhileTheRWPoolKeepsItsYield(t *testing.T) {
	dir := t.TempDir()
	conn, _, _ := livePool(t, dir)
	rw, err := OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	if got := laneFor(conn).pace(); got != 0 {
		t.Fatalf("live lane paced at %v; the live writer owns daemon.lock, so no Rust co-writer needs the yield", got)
	}
	if got := laneFor(rw).pace(); got != writeYield {
		t.Fatalf("rw lane pace=%v want %v", got, writeYield)
	}
}
