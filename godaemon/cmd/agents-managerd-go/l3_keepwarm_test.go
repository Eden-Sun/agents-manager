package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/keepwarm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lateproof"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func l3At(ago time.Duration) string {
	return time.Now().UTC().Add(-ago).Format("2006-01-02T15:04:05.000Z")
}

func l3Primary(t *testing.T) (*core, *l3Pane, string) {
	t.Helper()
	c, pane := l3Core(t, "UPDATE bots SET is_primary=1;")
	anchor := l3At(59 * time.Minute)
	l3Exec(t, c, `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('t-real','c','r','web','completed','ok',?,?)`, l3At(64*time.Minute), anchor)
	return c, pane, anchor
}

func l3Turns(t *testing.T, c *core) []string {
	t.Helper()
	return l3Rows(t, c, "SELECT COALESCE(client_request_id,'-')||' '||status||' '||delivery FROM turns WHERE id <> 't-real' ORDER BY id")
}

func wantL3(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %q, want %q", what, got, want)
	}
}

func TestAKeepWarmThatLosesTheBotLockToAUserPromptTypesNothing(t *testing.T) {
	c, pane, _ := l3Primary(t)
	ctx := context.Background()
	guard, err := c.state.BotLocks.LockBot(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); c.lcTurn.keepWarm.Sweep(ctx) }()
	l3Until(t, "the sweep decided to keep warm", func() bool { return c.lcTurn.windows.WindowOpen("r") })
	out, err := c.lcSend.send.Orchestrator.PromptExpectRunLocked(ctx, guard, "b", "the user's own words", "user-1", "r")
	if err != nil || out.Delivery != "ok" {
		t.Fatal(out, err)
	}
	guard.Unlock()
	<-done
	wantL3(t, "sent", pane.got(), "the user's own words")
	wantL3(t, "turns", l3Turns(t, c), "user-1 in_flight ok")
	if c.lcTurn.windows.WindowOpen("r") {
		t.Fatal("a keep-warm that was not sent must not leave its window open")
	}
}

func TestAUserPromptThatArrivesWhileAKeepWarmIsBeingTypedIsRefusedNotMixedIn(t *testing.T) {
	c, pane, anchor := l3Primary(t)
	ctx := context.Background()
	user := make(chan error, 1)
	pane.edit(func(p *l3Pane) {
		p.onTyped = func() {
			go func() {
				_, err := c.lcSend.send.Orchestrator.Prompt(ctx, "b", "the user's own words", "user-1")
				user <- err
			}()
		}
	})
	c.lcTurn.keepWarm.Sweep(ctx)
	var lc *ports.LcError
	if err := <-user; !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "a turn is already in flight" {
		t.Fatalf("the user is told a turn is in flight, got %v", err)
	}
	wantL3(t, "sent", pane.got(), keepwarm.KeepWarmText)
	wantL3(t, "turns", l3Turns(t, c), "keep-warm:"+anchor+" in_flight ok")
}

func TestTheSameKeepWarmIsTypedOnceHoweverOftenItIsAskedFor(t *testing.T) {
	c, pane, anchor := l3Primary(t)
	ctx := context.Background()
	crid, run := "keep-warm:"+anchor, ports.RunID("r")
	send := func() (ports.TurnID, error) {
		return c.lcTurn.warmTurns.SendPrompt(ctx, ports.PromptRequest{BotID: "b", Text: keepwarm.KeepWarmText, ClientRequestID: &crid, ExpectedRunID: &run})
	}
	type answer struct {
		turn ports.TurnID
		err  error
	}
	answers := make(chan answer, 4)
	for range cap(answers) {
		go func() { turn, err := send(); answers <- answer{turn, err} }()
	}
	var turn ports.TurnID
	for range cap(answers) {
		a := <-answers
		var te *ports.TurnError
		switch {
		case a.err == nil && turn == "":
			turn = a.turn
		case !errors.As(a.err, &te) || te.Kind != ports.TurnBusy:
			t.Fatalf("every later ask finds the turn in flight, got %+v", a)
		}
	}
	wantL3(t, "sent", pane.got(), keepwarm.KeepWarmText)

	l3Exec(t, c, "UPDATE turns SET status='completed', completed_at=? WHERE id=?", l3At(0), string(turn))
	if again, err := send(); err != nil || again != turn {
		t.Fatalf("a finished keep-warm answers with its own turn, got %q %v", again, err)
	}
	c.lcTurn.windows.Drop("r")
	if err := c.lcTurn.rearmWindows(ctx); err != nil {
		t.Fatal(err)
	}
	c.lcTurn.keepWarm.Sweep(ctx)
	wantL3(t, "sent after the turn finished and a restart", pane.got(), keepwarm.KeepWarmText)
	wantL3(t, "turns", l3Turns(t, c), crid+" completed ok")
}

func TestAKeepWarmWithAnUnprovenDeliveryIsNotTypedAgain(t *testing.T) {
	c, pane, anchor := l3Primary(t)
	pane.edit(func(p *l3Pane) { p.hideEcho = true })
	for range 3 {
		c.lcTurn.keepWarm.Sweep(context.Background())
	}
	wantL3(t, "sent", pane.got(), keepwarm.KeepWarmText)
	wantL3(t, "turns", l3Turns(t, c), "keep-warm:"+anchor+" in_flight unknown")
}

func TestAnUnprovenPromptIsWatchedOnceByTheOneLateProofAndPromotedWhenItShows(t *testing.T) {
	c, pane := l3Core(t, "")
	pane.edit(func(p *l3Pane) { p.hideEcho = true })
	out, err := c.lcSend.send.Orchestrator.Prompt(context.Background(), "b", "only shown later", "user-1")
	if err != nil || out.Delivery != "unknown" {
		t.Fatal(out, err)
	}
	if n := l3Watches(c); n != 1 || c.lcTurn.lateProof.PendingCount() != 0 {
		t.Fatalf("the send domain hands its pending to one watch: watches=%d pending=%d", n, c.lcTurn.lateProof.PendingCount())
	}
	wantL3(t, "durable rows", l3Rows(t, c, "SELECT turn_id FROM late_proof_pending"), out.TurnID)
	pane.edit(func(p *l3Pane) { p.transcript = append(p.transcript, "only shown later") })
	l3Until(t, "the turn is promoted", func() bool { return slices.Equal(l3Turns(t, c), []string{"user-1 in_flight ok"}) })
	l3Until(t, "the watch ends", func() bool { return l3Watches(c) == 0 })
	wantL3(t, "sent", pane.got(), "only shown later")
	wantL3(t, "durable rows", l3Rows(t, c, "SELECT turn_id FROM late_proof_pending"))
}

func TestAnOwedUnknownArmsTheLateProofOnlyWhenItIsWritten(t *testing.T) {
	c, pane := l3Core(t, "")
	ctx := context.Background()
	pane.edit(func(p *l3Pane) { p.hideEcho = true })
	l3DDL(t, c, "CREATE TRIGGER l3_block BEFORE UPDATE OF delivery ON turns WHEN NEW.delivery='unknown' BEGIN SELECT RAISE(ABORT,'l3 blocked'); END")
	_, err := c.lcSend.send.Orchestrator.Prompt(ctx, "b", "only shown later", "user-1")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUncommitted {
		t.Fatalf("an unwritten delivery is reported as uncommitted, got %v", err)
	}
	if c.lcSend.send.Owed.Owes("b") != 1 || l3Watches(c) != 0 || c.lcTurn.lateProof.PendingCount() != 1 {
		t.Fatalf("owes=%d watches=%d pending=%d", c.lcSend.send.Owed.Owes("b"), l3Watches(c), c.lcTurn.lateProof.PendingCount())
	}
	l3DDL(t, c, "DROP TRIGGER l3_block")
	l3Until(t, "the debt is written", func() bool {
		guard, err := c.state.BotLocks.LockBot(ctx, "b")
		if err != nil {
			t.Fatal(err)
		}
		defer guard.Unlock()
		return c.lcSend.send.Owed.SettleLocked(ctx, "b") == nil && c.lcSend.send.Owed.Owes("b") == 0
	})
	if n := l3Watches(c); n != 1 || c.lcTurn.lateProof.PendingCount() != 0 {
		t.Fatalf("watches=%d pending=%d", n, c.lcTurn.lateProof.PendingCount())
	}
	pane.edit(func(p *l3Pane) { p.transcript = append(p.transcript, "only shown later") })
	l3Until(t, "the turn is promoted", func() bool { return slices.Equal(l3Turns(t, c), []string{"user-1 in_flight ok"}) })
	wantL3(t, "sent", pane.got(), "only shown later")
}

func TestAnOwedUnknownOfAnEarlierTurnLeavesTheNextTurnsLateProofAlone(t *testing.T) {
	c, _ := l3Core(t, `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('old','c','r','web','in_flight','pending','t');`)
	ctx := context.Background()
	owed := c.lcSend.send.Owed
	l3DDL(t, c, "CREATE TRIGGER l3_block BEFORE UPDATE OF delivery ON turns WHEN NEW.delivery='unknown' BEGIN SELECT RAISE(ABORT,'l3 blocked'); END")
	if err := owed.Delivered(ctx, "b", "old", stop.DeliveryRecord{Stored: "unknown", AutoResend: true}); err == nil {
		t.Fatal("the write was supposed to be blocked")
	}
	c.lcTurn.lateProof.Note("r", lateproof.NewPending("claude", "%1", delivery.Proof{}, 0, 0, "the next turn", l3At(0), c.rt.Clock.MonoNow()))
	l3DDL(t, c, "DROP TRIGGER l3_block")
	guard, err := c.state.BotLocks.LockBot(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	err = owed.SettleLocked(ctx, "b")
	guard.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n := c.lcTurn.lateProof.PendingCount(); n != 1 {
		t.Fatalf("the old debt took the next turn's pending: %d left", n)
	}
}

func l3Watches(c *core) int {
	n := 0
	for _, name := range c.state.Background.Unfinished() {
		if strings.Contains(name, "late-proof-watch") {
			n++
		}
	}
	return n
}
