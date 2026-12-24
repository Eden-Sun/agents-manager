package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/resumegate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func l5Core(t *testing.T, startedAt string) (*core, *l3Pane) {
	t.Helper()
	c, pane := l3Core(t, "")
	l3Exec(t, c, "UPDATE runs SET resume_session_id='s-keep', started_at=? WHERE id='r'", startedAt)
	return c, pane
}

func l5Queue(t *testing.T, c *core, texts ...string) {
	t.Helper()
	for _, text := range texts {
		l3Exec(t, c, "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, prompt_text, created_at) VALUES (?,'c','web','queued','pending',?,?,?)", db.NewULID(), text, text, db.Now())
	}
}

func l5Flush(t *testing.T, c *core) {
	t.Helper()
	ctx := context.Background()
	guard, err := c.state.BotLocks.LockBot(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Unlock()
	if err := c.lcSend.send.Queue.FlushQueuedLocked(ctx, guard); err != nil {
		t.Fatal(err)
	}
}

func l5Started(t *testing.T, c *core, session string) {
	t.Helper()
	rt, err := c.lcObs.hooks.runtime()
	if err != nil {
		t.Fatal(err)
	}
	run := "r"
	if err := rt.processor.Process(context.Background(), hookrecv.HookBody{BotID: "b", Provider: "claude", RunID: &run, Payload: map[string]any{
		"hook_event_name": "SessionStart", "session_id": session, "source": "resume",
	}}); err != nil {
		t.Fatal(err)
	}
}

func l5Queued(t *testing.T, c *core, text string) {
	t.Helper()
	wantL3(t, "the queued prompt", l3Rows(t, c, "SELECT client_request_id||' '||status||' retries='||flush_retries||' run='||COALESCE(run_id,'none') FROM turns"), text+" queued retries=0 run=none")
}

func l5Outcome(t *testing.T, c *core) string {
	t.Helper()
	return l3Rows(t, c, "SELECT COALESCE(resume_outcome,'undecided') FROM runs WHERE id='r'")[0]
}

func l5Notes(t *testing.T, c *core) []string {
	t.Helper()
	return l3Rows(t, c, "SELECT content FROM messages WHERE conversation_id='c' AND role='system' ORDER BY rowid")
}

func l5WakesWithin(t *testing.T, c *core, sooner, later time.Duration) {
	t.Helper()
	q := c.lcSend.send.Queue
	if q.ArmRetry("b", later, func() {}) {
		t.Fatalf("no wake-up was armed within %s", later)
	}
	if !q.ArmRetry("b", sooner, func() {}) {
		t.Fatalf("the wake-up is armed sooner than %s", sooner)
	}
}

func TestAQueuedPromptWaitsForTheResumedSessionAndIsThenReleasedOnce(t *testing.T) {
	c, pane := l5Core(t, db.Now())
	l5Queue(t, c, "first words")
	l5Flush(t, c)
	l5Queued(t, c, "first words")
	wantL3(t, "sent before the session was confirmed", pane.got())
	l5WakesWithin(t, c, resumegate.VerifyWindow-30*time.Second, resumegate.VerifyWindow)

	for range 3 {
		l5Started(t, c, "s-keep")
	}
	if got := l5Outcome(t, c); got != "verified" {
		t.Fatal(got)
	}
	l3Until(t, "the prompt is typed", func() bool { return len(pane.got()) > 0 })
	l5Flush(t, c)
	l5Flush(t, c)
	wantL3(t, "sent", pane.got(), "first words")
	wantL3(t, "turns", l3Turns(t, c), "first words in_flight ok")
	wantL3(t, "notes", l5Notes(t, c))
}

func TestASessionThatIsNotTheOneAskedForSaysSoBeforeTheQueueIsReleased(t *testing.T) {
	c, pane := l5Core(t, db.Now())
	l5Queue(t, c, "first words")
	notes := make(chan []string, 1)
	pane.edit(func(p *l3Pane) { p.onTyped = func() { notes <- l5Notes(t, c) } })
	l5Started(t, c, "s-brand-new")
	if got := l5Outcome(t, c); got != "mismatch" {
		t.Fatal(got)
	}
	var before []string
	select {
	case before = <-notes:
	case <-time.After(20 * time.Second):
		t.Fatal("the queue was never released")
	}
	if !slices.ContainsFunc(before, func(n string) bool { return strings.Contains(n, "接不回") }) {
		t.Fatalf("the prompt went out before anyone was told: %q", before)
	}
	l3Until(t, "the prompt is submitted", func() bool { return len(pane.got()) > 0 })
	l5Flush(t, c)
	wantL3(t, "sent", pane.got(), "first words")
}

func TestAnUnconfirmedResumeIsGivenUpOnceAndTheQueueStillGoesOut(t *testing.T) {
	for name, started := range map[string]string{
		"the window has passed":     l3At(10 * time.Minute),
		"started_at cannot be read": "not a time",
	} {
		t.Run(name, func(t *testing.T) {
			c, pane := l5Core(t, started)
			l5Queue(t, c, "first words")
			l5Flush(t, c)
			wantL3(t, "sent", pane.got(), "first words")
			if got := l5Outcome(t, c); got != "unverified" {
				t.Fatal(got)
			}
			wantL3(t, "the session to compare with later", l3Rows(t, c, "SELECT resume_session_id FROM runs WHERE id='r'"), "s-keep")
			l3Exec(t, c, "UPDATE turns SET status='completed', completed_at=?", db.Now())
			l5Queue(t, c, "second words")
			l5Flush(t, c)
			wantL3(t, "sent", pane.got(), "first words", "second words")
			if notes := l5Notes(t, c); len(notes) != 1 || !strings.Contains(notes[0], "s-keep") || !strings.Contains(notes[0], "確認不了") {
				t.Fatalf("want one visible note, got %q", notes)
			}
		})
	}
}

func TestAGiveUpThatCannotBeWrittenStillReleasesTheQueue(t *testing.T) {
	c, pane := l5Core(t, l3At(10*time.Minute))
	l3DDL(t, c, "CREATE TRIGGER l5_block BEFORE UPDATE OF resume_outcome ON runs BEGIN SELECT RAISE(ABORT,'l5 blocked'); END")
	l5Queue(t, c, "first words")
	l5Flush(t, c)
	wantL3(t, "sent", pane.got(), "first words")
	if got := l5Outcome(t, c); got != "undecided" {
		t.Fatal(got)
	}
	wantL3(t, "notes", l5Notes(t, c))
}

func TestADirectPromptIsRefusedWhileTheResumeIsUnconfirmedButADispatchIsQueued(t *testing.T) {
	c, pane := l5Core(t, db.Now())
	ctx := context.Background()
	o := c.lcSend.send.Orchestrator
	_, err := o.Prompt(ctx, "b", "typed by the user", "req-user")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "resume_unverified" || lc.Body["session_id"] != "s-keep" {
		t.Fatal(err)
	}
	if wait, ok := lc.Body["retry_after_s"].(int64); !ok || wait < 1 || wait > 120 {
		t.Fatalf("retry_after_s = %v", lc.Body["retry_after_s"])
	}
	wantL3(t, "turns after the refusal", l3Turns(t, c))
	wantL3(t, "messages after the refusal", l3Rows(t, c, "SELECT content FROM messages"))

	daemon := "daemon"
	out, err := o.PromptRelayedQueueable(ctx, "b", "work from the manager", "req-agm", &daemon, ports.QueueClassRelay)
	if err != nil || out.Delivery != "queued" {
		t.Fatal(out, err)
	}
	wantL3(t, "turns", l3Turns(t, c), "req-agm queued pending")
	wantL3(t, "sent", pane.got())
	l5WakesWithin(t, c, resumegate.VerifyWindow-30*time.Second, resumegate.VerifyWindow)

	l5Started(t, c, "s-keep")
	l3Until(t, "the dispatch is typed", func() bool { return slices.Equal(l3Turns(t, c), []string{"req-agm in_flight ok"}) })
	l3Exec(t, c, "UPDATE turns SET status='completed', completed_at=?", db.Now())
	if out, err := o.Prompt(ctx, "b", "typed by the user", "req-user"); err != nil || out.Delivery != "ok" {
		t.Fatal("the same request goes through unchanged once the session is confirmed", out, err)
	}
	wantL3(t, "sent", pane.got(), "work from the manager", "typed by the user")
}

func TestAnsweringATrustPromptDoesNotGiveUpOnTheResume(t *testing.T) {
	c, pane := l5Core(t, l3At(10*time.Minute))
	l5Queue(t, c, "first words")
	for _, status := range []string{"blocked", "idle"} {
		l3Exec(t, c, "UPDATE runs SET agent_status=? WHERE id='r'", status)
	}
	l5Flush(t, c)
	l5Queued(t, c, "first words")
	wantL3(t, "sent", pane.got())
	wantL3(t, "notes", l5Notes(t, c))
	if got := l5Outcome(t, c); got != "undecided" {
		t.Fatal(got)
	}
	l5WakesWithin(t, c, resumegate.UnblockGrace-30*time.Second, resumegate.UnblockGrace)
	l5Started(t, c, "s-keep")
	l3Until(t, "the prompt is typed", func() bool { return len(pane.got()) > 0 })
	wantL3(t, "sent", pane.got(), "first words")
}

func TestARestartWaitsOnTheOriginalDeadlineNotANewOne(t *testing.T) {
	before, _ := l5Core(t, l3At(60*time.Second))
	l5Queue(t, before, "first words")
	c, pane := l3Restart(t, before)
	fired := make(chan ports.BotID, 1)
	if n, err := c.lcSend.send.Queue.RearmRetriesWith(context.Background(), func(b ports.BotID) { fired <- b }); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	select {
	case <-fired:
	case <-time.After(20 * time.Second):
		t.Fatal("the re-armed wake-up never fired")
	}
	l5Flush(t, c)
	l5Queued(t, c, "first words")
	wantL3(t, "sent", pane.got())
	l5WakesWithin(t, c, 30*time.Second, resumegate.VerifyWindow-60*time.Second)
}
