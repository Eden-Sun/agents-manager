package runtime

import (
	"sync"
	"testing"
)

func TestAPromptSentWhileTheCompletedTurnHandsTheRunOverWaitsInsteadOfFailing(t *testing.T) {
	t.Parallel()
	g := newProd47(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseOwner := sync.OnceFunc(func() { close(release) })
	defer releaseOwner()
	g.arm("api_same_run_owner_before_exit", "run", func() {
		once.Do(func() { close(entered) })
		<-release
	})
	first, err := g.pr.send("api", "fixture", "first")
	if err != nil {
		t.Fatal(err)
	}
	await16(t, entered, "the first turn to be committed and emitted")
	if got := g.text("SELECT status FROM turns WHERE id=?", first.TurnID); got != "completed" {
		t.Fatal("the first turn already reads completed", got)
	}
	type sent struct {
		turn string
		err  error
	}
	second := go16(func() sent {
		out, err := g.pr.send("api", "fixture", "second")
		return sent{out.TurnID, err}
	})
	pending16(t, second, "a prompt sent before the owner exits")
	releaseOwner()
	got := result16(t, second, "the second prompt")
	if got.err != nil {
		t.Fatal("a prompt sent right after the turn completed must be admitted:", got.err)
	}
	g.completed(got.turn)
	if len(g.http.Seen()) != 2 {
		t.Fatal("both prompts reach the provider", len(g.http.Seen()))
	}
}
