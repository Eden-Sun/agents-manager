package deploywait

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func phoneRefusal(delivering ...string) error {
	rows := []map[string]any{}
	for _, name := range delivering {
		rows = append(rows, map[string]any{"bot_id": name, "name": name})
	}
	return ports.NewLcConflict("busy", map[string]any{"reason": "not_idle", "safety": map[string]any{
		"escalated": true, "phone_blocks": true, "delivering": rows, "working": []map[string]any{{"bot_id": "w", "name": "w"}},
	}})
}

func deliveringRefusal() error {
	return ports.NewLcConflict("busy", map[string]any{"reason": "not_idle", "safety": map[string]any{
		"escalated": true, "delivering": []map[string]any{{"bot_id": "d", "name": "d"}},
	}})
}

func TestAPhoneWaitIsShownButNeverNags(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 0)
	for range 40 {
		r.refuse(id, testSHA, phoneRefusal())
		r.tick()
		r.clk.now = r.clk.now.Add(5 * time.Minute)
	}
	if rows := r.inbox(); len(rows) != 0 {
		t.Fatalf("AGM was told %d times", len(rows))
	}
	w := r.cur()
	if len(r.ev) != 1 || w.NotifiedAt != nil || len(w.Blockers) != 1 || w.Blockers[0].Why != whyPhone {
		t.Fatalf("events=%v wait=%+v", r.ev, w)
	}
	v, ok := r.svc.View().(map[string]any)
	if !ok || v["phase"] != PhaseWaiting {
		t.Fatalf("view = %v", v)
	}
	r.refuse(id, testSHA, deliveringRefusal())
	r.tick()
	if r.cur().NotifiedAt != nil {
		t.Fatal("the three minutes start when the phone is put down")
	}
	r.clk.now = r.clk.now.Add(time.Duration(NotifyAfterSecs) * time.Second)
	r.tick()
	if len(r.inbox()) != 1 {
		t.Fatal("another blocker that lasts three minutes is still reported")
	}
}

func TestASilentPhoneWaitTellsThePageWhenItEnds(t *testing.T) {
	r := newRig(t)
	id := r.waiting(testSHA, 0)
	r.refuse(id, testSHA, phoneRefusal())
	r.grant(id, testSHA, true)
	if len(r.ev) != 2 || r.cur().Phase != PhaseSwapping {
		t.Fatalf("the mark must go away when the swap starts: %v", r.ev)
	}
	r.refuse(id, testSHA, phoneRefusal())
	r.clk.now = r.clk.now.Add(time.Duration(StaleSecs) * time.Second)
	r.tick()
	if len(r.ev) != 4 || r.cur().Phase != PhaseAbandoned || len(r.inbox()) != 0 {
		t.Fatalf("events=%v wait=%+v", r.ev, r.cur())
	}
}

func TestPuttingThePhoneDownStartsTheUnitOnce(t *testing.T) {
	r := newRig(t)
	inUse, kicks := true, 0
	r.svc.PhoneBlocks = func() bool { return inUse }
	r.svc.Kick = func(context.Context) error { kicks++; return nil }
	poll := func(want int, what string) {
		t.Helper()
		r.svc.resumeAfterPhone(r.ctx, r.clk.at(0))
		if kicks != want {
			t.Fatalf("%s: kicks = %d, want %d", what, kicks, want)
		}
	}
	poll(0, "nothing waits")
	id := r.waiting(testSHA, 0)
	r.refuse(id, testSHA, phoneRefusal())
	r.clk.now = r.clk.now.Add(time.Minute)
	poll(0, "still in use")
	inUse = false
	poll(1, "put down")
	poll(1, "same refusal")
	inUse = true
	poll(1, "picked up again")
	inUse = false
	poll(1, "the started run has not answered yet")
	r.refuse(id, testSHA, phoneRefusal())
	poll(1, "the refused run may still be ending")
	r.clk.now = r.clk.now.Add(time.Duration(phoneKickGapSecs) * time.Second)
	poll(2, "the started run met the phone again")
	r.refuse(id, testSHA, deliveringRefusal())
	r.clk.now = r.clk.now.Add(time.Minute)
	poll(2, "something else blocks")
	r.refuse(id, testSHA, phoneRefusal())
	r.clk.now = r.clk.now.Add(time.Minute)
	if _, err := r.svc.Escalate(r.ctx, r.cur().ID, false); err != nil {
		t.Fatal(err)
	}
	poll(2, "swap now already started it")
}
