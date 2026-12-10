package intents

import (
	"os"
	"strings"
	"sync"
	"testing"
)

func TestAHoldEndsOnlyWhenTheLastOneIsReleased(t *testing.T) {
	h := NewHolds()
	a, b := h.Begin("b-1"), h.Begin("b-1")
	a.Release()
	a.Release()
	if !h.InProgress("b-1") {
		t.Fatal("still held")
	}
	b.Release()
	if h.InProgress("b-1") {
		t.Fatal("released")
	}
	var nilHolds *Holds
	if nilHolds.InProgress("b-1") {
		t.Fatal("nil holds are not in progress")
	}
}

func TestHoldsAreRaceFree(t *testing.T) {
	h := NewHolds()
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x := h.Begin("b")
			_ = h.InProgress("b")
			x.Release()
		}()
	}
	wg.Wait()
	if h.InProgress("b") {
		t.Fatal("leak")
	}
}

func TestAdoptedRestartIntentsHoldUntilTheIntentIsSettled(t *testing.T) {
	f := newFix(t)
	r := f.insert("restart", "bot-a", "local", map[string]any{}, 900)
	f.insert("delete_bot", "bot-d", "local", map[string]any{}, 900)
	r2 := f.insert("restart", "bot-b", "local", map[string]any{}, 900)
	h := NewHolds()
	if err := h.AdoptOpenIntents(f.ctx, f.s); err != nil {
		t.Fatal(err)
	}
	if err := h.AdoptOpenIntents(f.ctx, f.s); err != nil {
		t.Fatal(err)
	}
	if !h.InProgress("bot-a") || !h.InProgress("bot-b") || h.InProgress("bot-d") {
		t.Fatal("adopt")
	}
	h.ReleaseIntent(r.ID)
	if h.InProgress("bot-a") {
		t.Fatal("double adopt must not leave a hold")
	}
	h.ReleaseIntent("unknown")
	h.RetainOpen(map[string]struct{}{r2.ID: {}})
	if !h.InProgress("bot-b") {
		t.Fatal("open kept")
	}
	h.RetainOpen(map[string]struct{}{})
	if h.InProgress("bot-b") {
		t.Fatal("settled released")
	}
	if err := h.AdoptOpenIntents(f.ctx, nil); err == nil {
		t.Fatal("unreadable store must surface an error")
	}
}

func TestRestartHoldSourceIsTheOneWePorted(t *testing.T) {
	b, err := os.ReadFile("../../../crates/am-lifecycle/src/lifecycle/restart_hold.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, lit := range []string{`filter(|i| i.kind == "restart")`, `"cannot list open restart intents; queued prompts are unprotected until recovery"`, `*n -= 1;`} {
		if !strings.Contains(string(b), lit) {
			t.Errorf("restart_hold.rs drifted: %s", lit)
		}
	}
}
