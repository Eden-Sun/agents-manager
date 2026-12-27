package delivery

import (
	"testing"
	"time"
)

func TestTypingBlocksFromItsStartAndForAMinuteAtMost(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tr := NewTypingTracker(func() time.Time { return now })
	active := func() bool { _, ok := tr.Active("b"); return ok }

	end := tr.Begin("b", "t")
	now = now.Add(MaxTypingBlock - time.Second)
	if turn, ok := tr.Active("b"); !ok || turn != "t" {
		t.Fatalf("59 s after the start: %q %v", turn, ok)
	}
	now = now.Add(time.Second)
	if active() {
		t.Fatal("still blocking after 60 s")
	}
	if !tr.Restart("b") || !active() {
		t.Fatal("the first key after a slow preparation must report the lapse and block again")
	}
	now = now.Add(30 * time.Second)
	if tr.Restart("b") {
		t.Fatal("nothing lapsed inside the minute")
	}
	now = now.Add(45 * time.Second)
	if !active() {
		t.Fatal("the minute counts from the last start")
	}
	tr.Begin("b", "nested")()
	if turn, ok := tr.Active("b"); !ok || turn != "nested" {
		t.Fatal("the end of a nested span must not end the outer one")
	}
	end()
	if active() || tr.Restart("b") || active() {
		t.Fatal("an ended span must neither block nor come back")
	}
}

func TestTakingTheWindowAndStartingToTypeExcludeEachOther(t *testing.T) {
	tr := NewTypingTracker(time.Now)
	taken := false
	attempted, begun, ended := make(chan bool), make(chan bool), make(chan struct{})
	quiet, err := tr.WhileQuiet(nil, func() error {
		go func() {
			blocked := !tr.mu.TryLock()
			if !blocked {
				tr.mu.Unlock()
			}
			attempted <- blocked
			end := tr.Begin("b", "t")
			begun <- taken
			end()
			close(ended)
		}()
		if !<-attempted {
			t.Error("typing lock was not held while the window was being taken")
		}
		taken = true
		return nil
	})
	if !quiet || err != nil {
		t.Fatal(quiet, err)
	}
	if !<-begun {
		t.Fatal("typing that begins after the window must be able to see it")
	}
	<-ended

	defer tr.Begin("other", "t")()
	refuse := func() error { t.Error("taken while a bot is typing"); return nil }
	if quiet, _ := tr.WhileQuiet(nil, refuse); quiet {
		t.Fatal("not quiet")
	}
	me := "other"
	if quiet, _ := tr.WhileQuiet(&me, func() error { return nil }); !quiet {
		t.Fatal("the requester's own typing does not count")
	}
}
