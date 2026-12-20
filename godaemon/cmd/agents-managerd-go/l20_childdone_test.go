package main

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const l20Seed = `
INSERT INTO bots (id, project_id, name, kind, inject_hooks, hook_token, managed_by, parent_bot_id, created_at) VALUES ('kid','p','l3-kid','claude',1,'h2','child','b','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('ck','kid','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, pane_typed, started_at) VALUES ('rk','kid','running','idle','%2','l3-kid','test',1,'2026-12-12T00:00:00.000Z');
`

func l20Idle(t *testing.T, c *core, p *l3Pane) {
	t.Helper()
	l3Transcript(t, c, p)
	p.edit(func(p *l3Pane) { p.fixed = map[string]string{"%2": "done\n" + l3Rule + "\n❯ \n" + l3Rule + "\n"} })
}

func l20Core(t *testing.T) (*core, *l3Pane) {
	t.Helper()
	c, pane := l3Core(t, l20Seed)
	l20Idle(t, c, pane)
	return c, pane
}

func l20Finish(t *testing.T, c *core, turn, reply string) {
	t.Helper()
	l3Exec(t, c, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES (?,'ck','rk','web','completed','ok',?,?)", turn, l3At(time.Minute), l3At(5*time.Second))
	l3Exec(t, c, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,'ck',?,'assistant',?,'hook',?)", db.NewULID(), turn, reply, l3At(5*time.Second))
}

func l20ParentTurns(t *testing.T, c *core) []string {
	t.Helper()
	return l3Rows(t, c, "SELECT COALESCE(client_request_id,'-')||' '||status FROM turns WHERE conversation_id='c' ORDER BY id")
}

func l20OneNotice(t *testing.T, sent []string, reply string) {
	t.Helper()
	if len(sent) != 1 || strings.Count(sent[0], reply) != 1 || !strings.Contains(sent[0], "l3-kid") {
		t.Fatalf("want one notice carrying %q once, got %q", reply, sent)
	}
}

func l20Reconciled(t *testing.T, c *core) {
	t.Helper()
	l3Until(t, "the completion event is done with the turn and a sweep judges it again", func() bool {
		return c.api.relay.deps.ChildDoneSweep(context.Background()) == 1
	})
}

func TestOneChildCompletionSeenByItsEventAndBySweepsReachesTheParentPaneOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	c, pane := l20Core(t)
	ctx := context.Background()
	l20Finish(t, c, "k1", "the work is done")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); c.sweepChildDone(ctx) }()
	}
	pollMessageHooks{c}.ChildDoneAfterCompletedTurn("k1")
	wg.Wait()
	l3Until(t, "the notice is typed", func() bool { return len(pane.got()) > 0 })
	c.sweepChildDone(ctx)
	l20OneNotice(t, pane.got(), "the work is done")
	wantL3(t, "parent turns", l20ParentTurns(t, c), "child-done:kid:k1 in_flight")
	l3Exec(t, c, "UPDATE turns SET status='completed', completed_at=? WHERE conversation_id='c'", l3At(0))
	l20Reconciled(t, c)
	l20OneNotice(t, pane.got(), "the work is done")
	wantL3(t, "parent turns after the last sweep", l20ParentTurns(t, c), "child-done:kid:k1 completed")
}

func TestANoticeThatWentOutIsNotSentAgainByTheNextDaemon(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	c, pane := l20Core(t)
	ctx := context.Background()
	l20Finish(t, c, "k1", "the work is done")
	c.sweepChildDone(ctx)
	l20OneNotice(t, pane.got(), "the work is done")

	next, after := l3Restart(t, c)
	l20Idle(t, next, after)
	pollMessageHooks{next}.ChildDoneAfterCompletedTurn("k1")
	next.sweepChildDone(ctx)
	l3Exec(t, next, "UPDATE turns SET status='completed', completed_at=? WHERE conversation_id='c'", l3At(0))
	l20Reconciled(t, next)
	if got := after.got(); len(got) != 0 {
		t.Fatalf("sent again after the restart: %q", got)
	}
	wantL3(t, "parent turns", l20ParentTurns(t, next), "child-done:kid:k1 completed")

	l20Finish(t, next, "k2", "a second piece of work")
	next.sweepChildDone(ctx)
	l20OneNotice(t, after.got(), "a second piece of work")
}

func TestACompletionDuringTheParentsTurnIsQueuedAndTypedOnceWhenThatTurnEnds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	c, pane := l20Core(t)
	ctx := context.Background()
	l3Exec(t, c, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at) VALUES ('busy','c','r','web','in_flight','ok','mine',?)", l3At(time.Minute))
	l3Exec(t, c, "UPDATE runs SET agent_status='working' WHERE id='r'")
	l20Finish(t, c, "k1", "the work is done")
	for range 3 {
		c.sweepChildDone(ctx)
	}
	if got := pane.got(); len(got) != 0 {
		t.Fatalf("typed into the parent's running turn: %q", got)
	}
	wantL3(t, "parent turns", l20ParentTurns(t, c), "child-done:kid:k1 queued", "mine in_flight")

	l3Exec(t, c, "UPDATE turns SET status='completed', completed_at=? WHERE id='busy'", l3At(0))
	l3Exec(t, c, "UPDATE runs SET agent_status='idle' WHERE id='r'")
	for range 2 {
		c.lcSend.send.Queue.ScheduleFlushQueued("b")
	}
	l3Until(t, "the queued notice is typed", func() bool { return len(pane.got()) > 0 })
	c.sweepChildDone(ctx)
	l20OneNotice(t, pane.got(), "the work is done")
}

func TestAParentWaitingForAResultGetsTheResultAndNoCompletionNotice(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	c, pane := l20Core(t)
	ctx := context.Background()
	l20Finish(t, c, "k1", "the work is done")
	l3Exec(t, c, "INSERT INTO relay_requests (id, from_bot_id, to_bot_id, client_request_id, prompt_text, attachments_json, to_turn_id, state, created_at) VALUES ('q1','b','kid','ask-1','please do it','[]','k1','delivered',?)", l3At(time.Minute))
	pollMessageHooks{c}.ChildDoneAfterCompletedTurn("k1")
	for range 3 {
		c.sweepChildDone(ctx)
	}
	l3Until(t, "the result is typed", func() bool { return len(pane.got()) > 0 })
	l3Exec(t, c, "UPDATE turns SET status='completed', completed_at=? WHERE conversation_id='c'", l3At(0))
	l20Reconciled(t, c)
	c.sweepChildDone(ctx)
	if got := pane.got(); len(got) != 1 || strings.Count(got[0], "the work is done") != 1 || !strings.Contains(got[0], "request_id=q1") {
		t.Fatalf("want the result of q1 once, got %q", got)
	}
	wantL3(t, "parent turns", l20ParentTurns(t, c), "relay-result:q1:r0 completed")
}

func TestACompletionIsReportedRightAwayWhenTheChildsBackgroundWorkCannotBeCounted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transcript reading (OpenRegular) is unsupported_on_windows and not yet ported")
	}
	c, pane := l20Core(t)
	pane.broken = "%2"
	l20Finish(t, c, "k1", "the work is done")
	c.sweepChildDone(context.Background())
	if n, known := c.bgCounts.Known("rk"); known {
		t.Fatalf("the child's pane cannot be read, yet %d jobs were counted", n)
	}
	l20OneNotice(t, pane.got(), "the work is done")
	if strings.Contains(pane.got()[0], "背景工作") {
		t.Fatalf("an unknown count must not be reported as background work: %q", pane.got())
	}
}
