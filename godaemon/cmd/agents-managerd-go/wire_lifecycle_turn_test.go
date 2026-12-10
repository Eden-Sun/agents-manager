package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/loginprompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type turnFakes struct {
	calls []string
}

func (f *turnFakes) StartBot(_ context.Context, bot ports.BotID) (ports.RunID, error) {
	f.calls = append(f.calls, "start:"+string(bot))
	return "r1", nil
}

func (f *turnFakes) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	f.calls = append(f.calls, "fence:"+string(host))
	return &ports.HostFence{HostID: host, Generation: 3}, nil
}

func (f *turnFakes) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ctx)
}

func (f *turnFakes) ClearLimitHitForBot(context.Context, db.Bot) error { return nil }

func (f *turnFakes) IdentityKnown(host, identity string) bool {
	return host == "m4p" && identity == "cc1"
}

const recheckBusy = "a turn is in flight or queued"

func seedTurnBot(t *testing.T, c *core, extra string) {
	t.Helper()
	if err := c.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','m4p','t');
INSERT INTO bots (id, project_id, name, kind, identity, hook_token, created_at) VALUES ('b','p','b','claude','cc1','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');
`+extra)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleTurnIsWiredIntoTheRuntimeSet(t *testing.T) {
	c := shadowCore(t, nil)
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if p := c.lcTurn.inputProblems(); len(p) != 0 {
		t.Fatal(p)
	}
	if c.rt.TurnControl != ports.TurnControl(c.lcTurn.control) || c.rt.TurnClose != ports.TurnCloseServices(c.lcTurn.turnClose) {
		t.Fatal("rt.TurnControl／rt.TurnClose must be the lcTurn adapters")
	}
	if _, pending := pendingPorts["TurnControl"]; pending {
		t.Fatal("TurnControl still pending")
	}
	var names []string
	for _, l := range c.loops {
		names = append(names, l.name)
	}
	for _, want := range []string{"keep-warm", "late-proof-sweep"} {
		if !slices.Contains(names, want) || knownLoops[want] != "W1E" {
			t.Error("loop", want, names)
		}
	}
	steps := map[string]int{}
	for _, s := range c.recover {
		steps[s.name] = s.order
	}
	if steps["keepwarm rearm_windows"] != 70 || steps["lateproof recover"] != 110 {
		t.Fatal(steps)
	}
}

func TestTurnInputsTableCatchesBothKindsOfDrift(t *testing.T) {
	c := shadowCore(t, nil)
	c.lcTurn.in.Limits = &turnFakes{}
	got := c.lcTurn.inputProblems()
	if len(got) != 1 || got[0] != "lcTurn.in.Limits 已接上，請把它從 pendingTurnInputs 移除（原登記 "+pendingTurnInputs["Limits"]+"）" {
		t.Fatal(got)
	}
	saved := pendingTurnInputs["AuthPush"]
	delete(pendingTurnInputs, "AuthPush")
	defer func() { pendingTurnInputs["AuthPush"] = saved }()
	c.lcTurn.in.Limits = nil
	if got := c.lcTurn.inputProblems(); len(got) != 1 || got[0] != "lcTurn.in.AuthPush 是 nil，也沒登記在 pendingTurnInputs" {
		t.Fatal(got)
	}
}

func TestTheWiredTurnPortsReachTheirInputsAndFailClosedWithout(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, "")
	ctx := context.Background()
	if c.lcTurn.in.Start != turnports.Starter(c.lcRun.start) || c.lcTurn.in.Stop != turnports.Stopper(c.lcRun.stop) ||
		c.lcTurn.in.Interrupts != turnports.Interrupter(c.lcRun.stop) || c.lcTurn.in.Hosts != loginprompt.HostGate(c.hosts.auth) ||
		c.lcTurn.in.Identities != loginprompt.KnownIdentities(c.hosts.tools) {
		t.Fatal("start／stop come from c.lcRun, the host gate and identities from c.hosts")
	}
	c.lcTurn.in.Start, c.lcTurn.in.Hosts = nil, nil
	var te *ports.TurnError
	if _, err := c.rt.TurnControl.StartBot(ctx, "b"); !errors.As(err, &te) || te.Kind != ports.TurnFailed {
		t.Fatal(err)
	}
	if _, err := c.rt.TurnClose.TurnCloseFence(ctx, "b"); err == nil {
		t.Fatal("an unwired fence must not look like success")
	}
	f := &turnFakes{}
	c.lcTurn.in.Start, c.lcTurn.in.Hosts = f, f
	if run, err := c.rt.TurnControl.StartBot(ctx, "b"); err != nil || run != "r1" {
		t.Fatal(run, err)
	}
	fence, err := c.rt.TurnClose.TurnCloseFence(ctx, "b")
	if err != nil || fence.HostID != "m4p" {
		t.Fatal(fence, err)
	}
	if !slices.Equal(f.calls, []string{"start:b", "fence:m4p"}) {
		t.Fatal(f.calls)
	}
}

func TestTheWiredKeepWarmReachesTheRealSlashAndRechecksUnderTheDaemonBotLock(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, "")
	ctx := context.Background()
	run := ports.RunID("r")
	err := c.lcTurn.warmTurns.CompactBot(ctx, "b", &run)
	var te *ports.TurnError
	if !errors.As(err, &te) || te.Message == recheckBusy || !strings.Contains(te.Message, `"reason"`) {
		t.Fatalf("an idle bot must reach prompt.Slash.CompactLocked and come back with its own refusal, got %v", err)
	}
	guard, err := c.state.BotLocks.LockBot(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.lcTurn.warmTurns.CompactBot(ctx, "b", &run) }()
	select {
	case err := <-done:
		t.Fatal("keep-warm must wait for the daemon's bot lock", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('q','c','web','queued','pending','t')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	guard.Unlock()
	if err := <-done; !errors.As(err, &te) || te.Kind != ports.TurnBusy || te.Message != recheckBusy {
		t.Fatal(err)
	}
}

func TestTheLateProofHostReadsThroughTheRuntimeSet(t *testing.T) {
	c := shadowCore(t, nil)
	session := "s"
	client, err := c.lcTurn.lateHost.ClientFor(context.Background(), db.Run{ID: "r", BotID: "b", HerdrSession: &session})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReadComposer(context.Background(), "pane"); err == nil {
		t.Fatal("no run pane reader yet: reading must fail, not return an empty screen")
	}
	if c.lcTurn.lateHost.IsScreenBusy("x") {
		t.Fatal("without a parser the screen is not busy")
	}
}

func TestLifecycleTurnLoopsStartAndJoinUnderShadowRun(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	seedTurnBot(t, c, "")
	c.start(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := c.state.Background.Unfinished()
		if slices.Contains(got, "keep-warm") && slices.Contains(got, "late-proof-sweep") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("loops did not start", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	begin := time.Now()
	if left := c.shutdown(nil); len(left) != 0 {
		t.Fatal(left)
	}
	if time.Since(begin) > 30*time.Second {
		t.Fatal("shutdown took too long")
	}
}

func TestTurnCloseReachesTheLoginPromptRegistry(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, "")
	ctx := context.Background()
	f := &turnFakes{}
	c.lcTurn.in.Hosts, c.lcTurn.in.Identities = f, f
	fence, err := c.rt.TurnClose.TurnCloseFence(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.rt.TurnClose.TurnCloseAuthFailure(ctx, "b", fence); err != nil {
		t.Fatal(err)
	}
	if n, ok := c.lcTurn.loginNeed.Get("m4p", "cc1"); !ok || n.Via != "turn_auth_failure" {
		t.Fatal(n, ok)
	}
	if err := c.rt.TurnClose.TurnCloseOK(ctx, "b", fence); err != nil {
		t.Fatal(err)
	}
	if !c.lcTurn.loginNeed.Empty() {
		t.Fatal("a good turn clears the marker")
	}
	c.state.Background.Wait()
}

func TestTheKeepWarmAndLateProofInstancesAreOwnedByLcTurnAndHandedToLcSend(t *testing.T) {
	c := shadowCore(t, nil)
	sh := c.lcTurn.shared()
	if sh.Windows == nil || sh.Ledger == nil || sh.KeepWarm == nil || sh.Runner == nil || sh.Late == nil {
		t.Fatal(sh)
	}
	if sh.Windows != c.lcTurn.windows || sh.Ledger != c.lcTurn.ledger || sh.KeepWarm != c.lcTurn.keepWarm || sh.Runner != c.lcTurn.warmTick || sh.Late != c.lcTurn.lateProof {
		t.Fatal("shared() must hand out the instances lcTurn itself drives")
	}
	if c.lcSend.late != sh.Late || c.lcSend.send.Late != sh.Late {
		t.Fatal("the send domain must use lcTurn's late proof service, not build its own")
	}
}
