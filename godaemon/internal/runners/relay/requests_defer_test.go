package relay

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestFirstNoticeDefersWhileBackgroundWorkRuns(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	tb := f.bot("bt", "claude")
	brun := f.run(tb)
	turn := f.turn(f.conv(tb), brun, "completed", db.Now(), db.Now())
	f.msg(f.conv(tb), turn, "assistant", "FIRST reply")
	rid := f.request(p.a, tb, turn, "delivered")
	bg := &fakeBackground{}
	bg.set(brun, 1)
	f.deps.Background = bg

	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 0 {
		t.Fatalf("notices while background running = %d, want 0 (deferred)", n)
	}
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", rid); *st != "answered" {
		t.Fatalf("state = %s, want answered (deferred, not lost)", *st)
	}
	if !f.deps.WaitingBackground(f.ctx, rid, tb) {
		t.Fatal("WaitingBackground = false, want true while deferred")
	}

	bg.set(brun, 0)
	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 1 {
		t.Fatalf("notices after background ends = %d, want 1", n)
	}
	if f.deps.WaitingBackground(f.ctx, rid, tb) {
		t.Fatal("WaitingBackground = true after release, want false")
	}
	_, text := f.noticeTurn(p.ac)
	if !strings.Contains(text, "FIRST reply") {
		t.Fatalf("notice text missing reply:\n%s", text)
	}
}

func TestDeferredNoticeReleasesAtTenMinuteDeadline(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	tb := f.bot("bt", "claude")
	brun := f.run(tb)
	turn := f.turn(f.conv(tb), brun, "completed", db.Now(), db.Now())
	f.msg(f.conv(tb), turn, "assistant", "DEADLINE reply")
	rid := f.request(p.a, tb, turn, "delivered")
	bg := &fakeBackground{}
	bg.set(brun, 2)
	f.deps.Background = bg

	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 0 {
		t.Fatalf("notices before deadline = %d, want 0", n)
	}
	f.exec("UPDATE relay_requests SET answered_at=? WHERE id=?", iso(-11*60*1e9), rid)
	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 1 {
		t.Fatalf("notices at deadline = %d, want 1", n)
	}
}

func TestDeferredNoticeSendsOnlyNewestTurn(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	tb := f.bot("bt", "claude")
	brun := f.run(tb)
	turn1 := f.turn(f.conv(tb), brun, "completed", at(-3*60*1e9), at(-3*60*1e9))
	f.msg(f.conv(tb), turn1, "assistant", "FIRST reply")
	rid := f.request(p.a, tb, turn1, "delivered")
	bg := &fakeBackground{}
	bg.set(brun, 1)
	f.deps.Background = bg

	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 0 {
		t.Fatalf("notices while deferred = %d, want 0", n)
	}

	turn2 := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,?,'external','completed','ok',?,?)", turn2, f.conv(tb), brun, at(-1*60*1e9), at(-1*60*1e9))
	f.msg(f.conv(tb), turn2, "assistant", "FINAL reply")
	bg.set(brun, 0)
	f.deps.Sweep(f.ctx)

	if n := f.notices(p.ac); n != 1 {
		t.Fatalf("notices after release = %d, want exactly 1 (final only)", n)
	}
	_, text := f.noticeTurn(p.ac)
	if !strings.Contains(text, "FINAL reply") || strings.Contains(text, "FIRST reply") {
		t.Fatalf("notice must carry only the newest turn reply:\n%s", text)
	}
	if got := f.str("SELECT to_turn_id FROM relay_requests WHERE id=?", rid); *got != turn2 {
		t.Fatalf("to_turn_id = %s, want newest turn %s", *got, turn2)
	}
}

func TestFirstNoticeNotDeferredWithoutSignal(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	tb := f.bot("bt", "grok")
	brun := f.run(tb)
	turn := f.turn(f.conv(tb), brun, "completed", db.Now(), db.Now())
	f.msg(f.conv(tb), turn, "assistant", "NOSIGNAL reply")
	_ = f.request(p.a, tb, turn, "delivered")
	// grok has no background marker: no count is ever recorded for its run.
	bg := &fakeBackground{}
	f.deps.Background = bg

	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 1 {
		t.Fatalf("notices without signal = %d, want 1 (notify as before)", n)
	}
}

func TestDeferredNoticeReleasesWhenTargetStops(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	tb := f.bot("bt", "claude")
	brun := f.run(tb)
	turn := f.turn(f.conv(tb), brun, "completed", db.Now(), db.Now())
	f.msg(f.conv(tb), turn, "assistant", "STOPPED reply")
	rid := f.request(p.a, tb, turn, "delivered")
	bg := &fakeBackground{}
	bg.set(brun, 1)
	f.deps.Background = bg

	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 0 {
		t.Fatalf("notices while deferred = %d, want 0", n)
	}
	f.exec("UPDATE runs SET state='exited' WHERE id=?", brun)
	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 1 {
		t.Fatalf("notices after target stops = %d, want 1", n)
	}
	_ = rid
}
