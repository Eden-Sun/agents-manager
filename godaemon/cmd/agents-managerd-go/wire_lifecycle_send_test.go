package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestSendDomainIsBuiltOnTheSharedCore(t *testing.T) {
	c := shadowCore(t, nil)
	s := c.lcSend
	if s.send == nil || s.late == nil || s.keepWarm == nil {
		t.Fatalf("send wiring is incomplete: %+v", s)
	}
	if s.send.Late != s.late {
		t.Fatal("the send domain must use the one late-proof service")
	}
	if c.events.in.Nudge == nil || c.events.in.Queue == nil {
		t.Fatal("the nudge and queue event inputs belong to this domain")
	}
	for _, name := range []string{"Nudge", "Queue"} {
		if _, pending := pendingEventInputs[name]; pending {
			t.Fatalf("%s is wired but still listed as pending", name)
		}
	}
	found, debts := false, false
	for _, r := range c.recover {
		found = found || (r.name == "queue rearm_retries" && r.order == sendwire.RearmQueueOrder)
		debts = debts || (r.name == "recover_live_apply_debts" && r.order == sendwire.RecoverLiveDebtsOrder)
	}
	if !found || !debts {
		t.Fatal("the queue re-arm must run at startup")
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSendDomainRefusesInShadowUntilItsPeersAreWired(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := db.WithWriteTxBudget(context.Background(), c.bgWait)
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','send','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane','test','2026-01-01T00:00:00.000Z');`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err := c.lcSend.send.Orchestrator.Prompt(ctx, "b", "hello", "crid-1")
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("a prompt with no maintenance port must be refused, got %v", err)
	}
	if len(c.lcSend.send.Missing()) == 0 {
		t.Fatal("unwired peers must be listed")
	}
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("the refused prompt reached out %d times", n)
	}
	called := ""
	c.lcSend.peers.RelayQueueDenial = func(_ context.Context, turn ports.TurnID) (*string, error) { called = turn; return nil, nil }
	if strings.Contains(strings.Join(c.lcSend.send.Missing(), ","), "RelayQueueDenial") || called != "" {
		t.Fatal("a peer assigned after wiring must be seen at call time")
	}
}

func TestSendEventInputsReachTheSendServices(t *testing.T) {
	c := shadowCore(t, nil)
	c.events.in.Nudge.PokeResumeNudge("nobody")
	c.events.in.Queue.DeferredLive("nobody")
	if left := c.state.Background.Unfinished(); len(left) != 0 {
		t.Fatalf("an idle edge with nothing deferred must not spawn work: %v", left)
	}
	if !c.lcSend.send.Deferred.Defer("nobody", []string{"fast"}, "base", "next", false) {
		t.Fatal("deferring must be accepted")
	}
	c.events.in.Queue.DeferredLive("nobody")
	if left := c.state.Background.Unfinished(); len(left) != 1 {
		t.Fatalf("the idle edge must schedule the deferred apply: %v", left)
	}
	if gaps := c.lcSend.gaps(); len(gaps) == 0 {
		t.Fatal("unwired peers must be listed as gaps")
	}
	if _, armed := c.lcSend.send.Nudger.ArmedRun("nobody"); armed {
		t.Fatal("poking a bot with no armed nudge must not arm one")
	}
}

func TestShadowRunRearmsTheQueueAndShutsDownClean(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	ctx := db.WithWriteTxBudget(context.Background(), c.bgWait)
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','send','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('q','c','web','queued','pending','2026-01-01T00:00:00.000Z');`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pending, err := c.lcSend.send.Queue.PendingRetries(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	c.start(context.Background())
	if left := c.shutdown(nil); len(left) != 0 {
		t.Fatalf("shutdown left %v running", left)
	}
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("the shadow run reached out %d times", n)
	}
}
