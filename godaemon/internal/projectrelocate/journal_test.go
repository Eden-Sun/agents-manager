package projectrelocate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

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
