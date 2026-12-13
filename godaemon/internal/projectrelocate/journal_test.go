package projectrelocate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *env) halfMoved(nw string) (core.Relocation, string) {
	e.t.Helper()
	a := e.bot("half")
	e.exec("UPDATE bots SET cwd=? WHERE id=?", e.old+"/sub", a)
	rel, err := e.r.Prepare(e.ctx, "p", nw)
	if err != nil || rel == nil {
		e.t.Fatalf("prepare %+v %v", rel, err)
	}
	if err := e.r.Begin(e.ctx, "p", rel); err != nil || rel.Intent == "" {
		e.t.Fatalf("begin %+v %v", rel, err)
	}
	rel.Release()
	e.exec("UPDATE projects SET path=? WHERE id='p'", nw)
	return *rel, a
}

func (e *env) journalStatus(id string) string {
	e.t.Helper()
	got := e.strings("SELECT status FROM intents WHERE id=?", id)
	if len(got) != 1 {
		e.t.Fatalf("journal %s = %v", id, got)
	}
	return got[0]
}

func TestResendingTheSamePathFinishesAHalfDoneMove(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	first, a := e.halfMoved(nw)
	if rel, err := e.r.Prepare(e.ctx, "p", nw); err != nil || rel == nil {
		t.Fatalf("resend must not be a no-op: %+v %v", rel, err)
	} else {
		rel.Release()
	}
	rel, err := e.relocate(nil, nw)
	if err != nil || rel == nil {
		t.Fatalf("resend %+v %v", rel, err)
	}
	if rel.Old != e.old || rel.New != nw || rel.Intent != first.Intent {
		t.Fatalf("resumed relocation %+v, first %+v", rel, first)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", a); got[0] != nw+"/sub" {
		t.Fatalf("cwd = %v", got)
	}
	if s := e.journalStatus(first.Intent); s != "done" {
		t.Fatalf("journal %s", s)
	}
	if err := e.r.RewriteDB(e.ctx, "p", first); !errors.Is(err, errJournalClosed) {
		t.Fatalf("second rewrite of a finished move: %v", err)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", a); got[0] != nw+"/sub" {
		t.Fatalf("cwd after second rewrite = %v", got)
	}
	if rel, err := e.r.Prepare(e.ctx, "p", nw); rel != nil || err != nil {
		t.Fatalf("finished move is a no-op again: %+v %v", rel, err)
	}
}

func TestAnOpenMoveBlocksADifferentPath(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	e.halfMoved(nw)
	other := filepath.Join(e.dir, "third")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := e.r.Prepare(e.ctx, "p", other)
	if lc := lcOf(t, err); lc.Kind != ports.LcConflict || lc.Body["reason"] != "relocate_pending" || lc.Body["new"] != nw {
		t.Fatalf("different path: %v", err)
	}
}

func TestRestartFinishesOrDropsOpenMoves(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	rel, a := e.halfMoved(nw)
	e.r.RecoverHost(e.ctx, "local")
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", a); got[0] != nw+"/sub" {
		t.Fatalf("cwd = %v", got)
	}
	if s := e.journalStatus(rel.Intent); s != "done" {
		t.Fatalf("journal %s", s)
	}

	back := newEnv(t)
	moved := back.moved()
	stale, b := back.halfMoved(moved)
	back.exec("UPDATE projects SET path=? WHERE id='p'", back.old)
	back.r.RecoverHost(back.ctx, "local")
	if got := back.strings("SELECT cwd FROM bots WHERE id=?", b); got[0] != back.old+"/sub" {
		t.Fatalf("cwd of a move that never reached config = %v", got)
	}
	if s := back.journalStatus(stale.Intent); s != "abandoned" {
		t.Fatalf("journal %s", s)
	}
}

func TestASecondResendWaitingOnTheFirstEndsAsANoOp(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	first, a := e.halfMoved(nw)
	held, err := e.r.Prepare(e.ctx, "p", nw)
	if err != nil || held == nil || held.Intent != first.Intent {
		t.Fatalf("first resend %+v %v", held, err)
	}
	type prepared struct {
		rel *core.Relocation
		err error
	}
	second := make(chan prepared, 1)
	go func() {
		rel, err := e.r.Prepare(e.ctx, "p", nw)
		second <- prepared{rel, err}
	}()
	select {
	case got := <-second:
		t.Fatalf("second resend did not wait for the first: %+v %v", got.rel, got.err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := e.r.RewriteDB(e.ctx, "p", *held); err != nil {
		t.Fatal(err)
	}
	held.Release()
	got := <-second
	if got.rel != nil {
		got.rel.Release()
		err := e.r.RewriteDB(e.ctx, "p", *got.rel)
		t.Fatalf("second resend got a move to redo (%+v); its rewrite says %v, and the API would then restore the old path in config.toml", got.rel, err)
	}
	if got.err != nil {
		t.Fatalf("second resend: %v", got.err)
	}
	if s := e.journalStatus(first.Intent); s != "done" {
		t.Fatalf("journal %s", s)
	}
	if got := e.strings("SELECT cwd FROM bots WHERE id=?", a); got[0] != nw+"/sub" {
		t.Fatalf("cwd = %v", got)
	}
}

func TestAResendWaitingOnAnAbandonedMoveStartsItAgain(t *testing.T) {
	e := newEnv(t)
	nw := e.moved()
	first, _ := e.halfMoved(nw)
	held, err := e.r.Prepare(e.ctx, "p", nw)
	if err != nil || held == nil {
		t.Fatalf("first resend %+v %v", held, err)
	}
	second := make(chan *core.Relocation, 1)
	go func() {
		rel, err := e.r.Prepare(e.ctx, "p", nw)
		if err != nil {
			t.Error(err)
		}
		second <- rel
	}()
	time.Sleep(100 * time.Millisecond)
	e.exec("UPDATE projects SET path=? WHERE id='p'", e.old)
	e.r.Abandon(e.ctx, first, "config.toml was restored to the old path")
	held.Release()
	rel := <-second
	if rel == nil {
		t.Fatal("the move was dropped")
	}
	defer rel.Release()
	if rel.Old != e.old || rel.New != nw || rel.Intent != "" {
		t.Fatalf("restarted move %+v", rel)
	}
}
