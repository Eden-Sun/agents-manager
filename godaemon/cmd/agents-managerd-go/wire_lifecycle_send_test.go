package main

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestSendDomainIsBuiltOnTheSharedCore(t *testing.T) {
	c := shadowCore(t, nil)
	s := c.lcSend
	if s.send == nil {
		t.Fatalf("send wiring is incomplete: %+v", s)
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
	c.lcSend.peers.ResumeGate = nil
	_, err := c.lcSend.send.Orchestrator.Prompt(ctx, "b", "hello", "crid-1")
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("a prompt with no resume gate must be refused, got %v", err)
	}
	if got := c.lcSend.send.Missing(); !slices.Equal(got, []string{"ResumeGate"}) {
		t.Fatalf("Missing() = %v, want exactly the pulled ResumeGate", got)
	}
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("the refused prompt reached out %d times", n)
	}
	called := ""
	c.lcSend.peers.ArmStall = func(_ context.Context, _ ports.RunID, _ ports.BotID, turn ports.TurnID) { called = turn }
	if strings.Contains(strings.Join(c.lcSend.send.Missing(), ","), "ArmStall") || called != "" {
		t.Fatal("a peer assigned after wiring must be seen at call time")
	}
}

func TestSendEventInputsReachTheSendServices(t *testing.T) {
	c := shadowCore(t, nil)
	nudge, queue := sendNudge{c.lcSend.send}, sendQueueFlush{w: c.lcSend.send, ctx: c.lifetime()}
	nudge.PokeResumeNudge("nobody")
	queue.DeferredLive("nobody")
	if left := c.state.Background.Unfinished(); len(left) != 0 {
		t.Fatalf("an idle edge with nothing deferred must not spawn work: %v", left)
	}
	if !c.lcSend.send.Deferred.Defer("nobody", []string{"fast"}, "base", "next", false) {
		t.Fatal("deferring must be accepted")
	}
	queue.DeferredLive("nobody")
	if left := c.state.Background.Unfinished(); len(left) != 1 {
		t.Fatalf("the idle edge must schedule the deferred apply: %v", left)
	}
	if gaps := c.lcSend.gaps(); len(gaps) != 0 {
		t.Fatalf("every send peer is wired in the shadow assembly, gaps = %v", gaps)
	}
	if _, armed := c.lcSend.send.Nudger.ArmedRun("nobody"); armed {
		t.Fatal("poking a bot with no armed nudge must not arm one")
	}
}

func TestShadowRunRearmsTheQueueAndShutsDownClean(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	allowed := map[string][]string{
		"host exec":            {"/github.(*Detector).run", "/runaux.(*Models).execRaw", "/tools.execText"},
		"api http":             {"/codexreset.portTransport.RoundTrip", "/upstreamupdate.HTTPFetch.Get"},
		previewLoopbackRefusal: {".wireHosts.func"},
	}
	var mu sync.Mutex
	var unexpected []string
	var observed int64
	c.deny.onRefusal = func(what string) {
		pcs := make([]uintptr, 32)
		n := runtime.Callers(2, pcs)
		frames := runtime.CallersFrames(pcs[:n])
		matched := false
		var names []string
		for {
			frame, more := frames.Next()
			names = append(names, frame.Function)
			for _, owner := range allowed[what] {
				if strings.Contains(frame.Function, owner) {
					matched = true
				}
			}
			if !more {
				break
			}
		}
		if !matched && what == "host exec" {
			has := func(suffix string) bool {
				return slices.ContainsFunc(names, func(name string) bool { return strings.HasSuffix(name, suffix) })
			}
			inClosureOf := func(fn string) bool {
				return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(name, fn+".") })
			}
			quotaPoll := (inClosureOf("/runners/quota.AgyDeps.PollOnce") || inClosureOf("/runners/quota.GrokDeps.PollOnce") ||
				inClosureOf("/runners/quota.ClaudeDeps.PollOnce") || inClosureOf("/runners/quota.CodexDeps.PollOnce")) &&
				has("/agents-managerd-go.(*quotaRun).detect")
			musePoll := inClosureOf("/runners/quota.MuseDeps.PollOnce") &&
				has("agents-managerd-go.(*core).detectHostTools")
			matched = (quotaPoll || musePoll) &&
				has("/tools.Detect") &&
				(has("/tools.RemotePathExec.Exec") || has("/hostbaseline.(*Service).DetectTools"))
		}
		mu.Lock()
		defer mu.Unlock()
		observed++
		if !matched {
			unexpected = append(unexpected, what+": "+strings.Join(names, " | "))
		}
	}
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
	mu.Lock()
	defer mu.Unlock()
	if len(unexpected) != 0 || observed != c.deny.Calls() {
		t.Fatalf("unknown or unrecorded outbound attempts: %v observed=%d denied=%d", unexpected, observed, c.deny.Calls())
	}
	if c.deny.CallsFor("host exec") == 0 {
		t.Fatal("startup must reject the project detection attempt")
	}
}
