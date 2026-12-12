package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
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

func (f *turnFakes) ArmStall(context.Context, ports.RunID, ports.BotID, ports.TurnID) {}

func (f *turnFakes) ArmProgress(context.Context, ports.RunID, ports.BotID, ports.TurnID) {}

func (f *turnFakes) ClearLimitHitForBot(context.Context, db.Bot) error { return nil }

func (f *turnFakes) IdentityKnown(host, identity string) bool {
	return host == "m4p" && identity == "cc1"
}

func (f *turnFakes) PromptExpectRunLocked(_ context.Context, g ports.BotLockGuard, bot, _, _, run string) (ports.PromptOut, error) {
	f.calls = append(f.calls, "locked_prompt:"+bot+":"+run+":"+map[bool]string{true: "held", false: "free"}[g.Held()])
	return ports.PromptOut{TurnID: "tw"}, nil
}

func (f *turnFakes) CompactLocked(_ context.Context, _ ports.BotLockGuard, bot string, _ *string) (prompt.LoginOut, error) {
	f.calls = append(f.calls, "locked_compact:"+bot)
	return prompt.LoginOut{}, nil
}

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
	pendingTurnInputs["Watchdogs"] = "test"
	defer delete(pendingTurnInputs, "Watchdogs")
	got := c.lcTurn.inputProblems()
	if len(got) != 1 || got[0] != "lcTurn.in.Watchdogs 已接上，請把它從 pendingTurnInputs 移除（原登記 test）" {
		t.Fatal(got)
	}
	delete(pendingTurnInputs, "Watchdogs")
	c.lcTurn.in.Watchdogs = nil
	if got := c.lcTurn.inputProblems(); len(got) != 1 || got[0] != "lcTurn.in.Watchdogs 是 nil，也沒登記在 pendingTurnInputs" {
		t.Fatal(got)
	}
}

func TestTheWiredTurnPortsReachTheirInputsAndFailClosedWithout(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, "")
	ctx := context.Background()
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

func TestTheWiredKeepWarmRechecksUnderTheDaemonBotLock(t *testing.T) {
	c := shadowCore(t, nil)
	seedTurnBot(t, c, "")
	f := &turnFakes{}
	c.lcTurn.in.Locked = f
	ctx := context.Background()
	run := ports.RunID("r")
	if turn, err := c.lcTurn.warmTurns.SendPrompt(ctx, ports.PromptRequest{BotID: "b", Text: "w", ExpectedRunID: &run}); err != nil || turn != "tw" {
		t.Fatal(turn, err)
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
	var te *ports.TurnError
	if err := <-done; !errors.As(err, &te) || te.Kind != ports.TurnBusy {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"locked_prompt:b:r:held"}) {
		t.Fatal(f.calls)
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

func TestTheKeepWarmAndLateProofInstancesAreOwnedByLcTurn(t *testing.T) {
	c := shadowCore(t, nil)
	sh := c.lcTurn.shared()
	if sh.Windows == nil || sh.Ledger == nil || sh.KeepWarm == nil || sh.Runner == nil || sh.Late == nil {
		t.Fatal(sh)
	}
	if sh.Windows != c.lcTurn.windows || sh.Ledger != c.lcTurn.ledger || sh.KeepWarm != c.lcTurn.keepWarm || sh.Runner != c.lcTurn.warmTick || sh.Late != c.lcTurn.lateProof {
		t.Fatal("shared() must hand out the instances lcTurn itself drives")
	}
}

type turnEventFakes struct{ calls []string }

func (*turnEventFakes) PortMode() ports.Mode { return ports.ModeReplay }

func (f *turnEventFakes) Publish(_ context.Context, e ports.TurnEvent) error {
	f.calls = append(f.calls, "publish:"+string(e.BotID))
	return nil
}

func (f *turnEventFakes) TurnChanged(_ context.Context, turn ports.TurnID) error {
	f.calls = append(f.calls, "turn:"+string(turn))
	return nil
}

func (f *turnEventFakes) Emit(_ context.Context, e ports.EventEnvelope) (ports.EventSeq, error) {
	f.calls = append(f.calls, "emit:"+e.Kind)
	return 7, nil
}

func (f *turnEventFakes) BotStatusChanged(_ context.Context, bot ports.BotID) error {
	f.calls = append(f.calls, "status:"+string(bot))
	return nil
}

func (f *turnEventFakes) CurrentSeq() ports.EventSeq { return 9 }

func TestTheTurnDomainReadsTheEventPortsWhenCalledAndFailsClosedWithout(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	rt := rtSlots{c}
	c.rt.TurnEvents, c.rt.EventSink = nil, nil
	unavailable := func(err error) bool {
		var pe *ports.PortError
		return errors.As(err, &pe) && pe.Kind == ports.PortUnavailable
	}
	if err := rt.Publish(ctx, ports.TurnEvent{BotID: "b"}); !unavailable(err) {
		t.Fatal(err)
	}
	if err := rt.TurnChanged(ctx, "t"); !unavailable(err) {
		t.Fatal(err)
	}
	if seq, err := rt.Emit(ctx, ports.EventEnvelope{Kind: "k"}); seq != 0 || !unavailable(err) {
		t.Fatal(seq, err)
	}
	if err := rt.BotStatusChanged(ctx, "b"); !unavailable(err) {
		t.Fatal(err)
	}
	if rt.CurrentSeq() != 0 {
		t.Fatal(rt.CurrentSeq())
	}
	f := &turnEventFakes{}
	c.rt.TurnEvents, c.rt.EventSink = f, f
	if err := rt.Publish(ctx, ports.TurnEvent{BotID: "b"}); err != nil {
		t.Fatal(err)
	}
	if seq, err := rt.Emit(ctx, ports.EventEnvelope{Kind: "k"}); seq != 7 || err != nil {
		t.Fatal(seq, err)
	}
	if err := rt.BotStatusChanged(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if rt.CurrentSeq() != 9 {
		t.Fatal(rt.CurrentSeq())
	}
	c.lcTurn.lateHost.EmitTurn(ctx, "t9")
	if !slices.Equal(f.calls, []string{"publish:b", "emit:k", "status:b", "turn:t9"}) {
		t.Fatal("the late proof host must publish through the port wired after it was built", f.calls)
	}
}

func TestEveryUnwiredTurnSlotFailsClosedWithoutPanicking(t *testing.T) {
	c := shadowCore(t, nil)
	c.lcTurn.in = turnInputs{}
	assertTurnSlotsFailClosed(t, turnSlots{c})
}

func TestATypedNilTurnInputIsUnwiredWhenCalledAndReportedAtStartup(t *testing.T) {
	c := shadowCore(t, nil)
	wired := c.lcTurn.in
	if got := c.lcTurn.inputProblems(); len(got) != 0 {
		t.Fatalf("wired inputProblems = %v", got)
	}
	typedNil := reflect.Zero(reflect.TypeOf((*turnSlots)(nil)))
	fields := reflect.TypeOf(turnInputs{})
	for i := 0; i < fields.NumField(); i++ {
		name := fields.Field(i).Name
		if !typedNil.Type().Implements(fields.Field(i).Type) {
			t.Fatalf("(*turnSlots)(nil) cannot stand in for lcTurn.in.%s", name)
		}
		c.lcTurn.in = turnInputs{}
		reflect.ValueOf(&c.lcTurn.in).Elem().Field(i).Set(typedNil)
		t.Run(name, func(t *testing.T) {
			assertTurnSlotsFailClosed(t, turnSlots{c})
			c.lcTurn.in = wired
			reflect.ValueOf(&c.lcTurn.in).Elem().Field(i).Set(typedNil)
			want := "lcTurn.in." + name + " 接到 typed nil（nil 指標包成介面），呼叫時一律當未接；請接真的實例或保持 nil"
			missing := "lcTurn.in." + name + " 是 nil，也沒登記在 pendingTurnInputs"
			if got := c.lcTurn.inputProblems(); !slices.Equal(got, []string{missing, want}) {
				t.Fatalf("inputProblems = %v", got)
			}
			if err := c.validate(); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("core.validate must refuse a typed nil input, got %v", err)
			}
		})
	}
}

func assertTurnSlotsFailClosed(t *testing.T, s turnSlots) {
	t.Helper()
	ctx := context.Background()
	run := "r"
	fence := ports.HostFence{HostID: "m4p", Generation: 1}
	unavailable := func(name string, err error) {
		t.Helper()
		var pe *ports.PortError
		if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
			t.Errorf("%s without its input = %v, want PortUnavailable", name, err)
		}
	}
	_, err := s.StartBot(ctx, "b")
	unavailable("StartBot", err)
	_, err = s.StopBot(ctx, "b")
	unavailable("StopBot", err)
	unavailable("InterruptTurn", s.InterruptTurn(ctx, "b", nil))
	_, err = s.Prompt(ctx, "b", "x", "c")
	unavailable("Prompt", err)
	_, err = s.PromptExpectRun(ctx, "b", "x", "c", run)
	unavailable("PromptExpectRun", err)
	_, err = s.PromptFromAPIQueueIfBusy(ctx, "b", "x", "c", nil, prompt.RelaySrc{}, false, nil)
	unavailable("PromptFromAPIQueueIfBusy", err)
	_, err = s.Compact(ctx, "b", &run)
	unavailable("Compact", err)
	_, err = s.PromptExpectRunLocked(ctx, nil, "b", "x", "c", run)
	unavailable("PromptExpectRunLocked", err)
	_, err = s.CompactLocked(ctx, nil, "b", &run)
	unavailable("CompactLocked", err)
	_, err = s.Fence(ctx, "m4p")
	unavailable("Fence", err)
	ran := false
	_, err = s.RunIfCurrent(ctx, fence, func(context.Context) error { ran = true; return nil })
	unavailable("RunIfCurrent", err)
	if ran {
		t.Error("RunIfCurrent without a host gate must not run the callback")
	}
	unavailable("ClearLimitHitForBot", s.ClearLimitHitForBot(ctx, db.Bot{ID: "b"}))
	if s.IdentityKnown("m4p", "cc1") {
		t.Error("IdentityKnown without its input must be false")
	}
	s.HostChanged(ctx, fence)
	s.SpawnAuthPush(ctx, "m4p", "claude", "cc1")
	s.ClearAuthPush("m4p", "claude", "cc1")
	s.ClearAuthPushAllKinds("m4p", "cc1")
	s.RecheckIdentityLogin(ctx, "m4p", "cc1", fence)
	s.OnTurnAuthFailure(ctx, db.Bot{ID: "b"}, fence)
	s.ArmStall(ctx, "r", "b", "t")
	s.ArmProgress(ctx, "r", "b", "t")
}

func TestAStaleTurnInputTableEntryIsReported(t *testing.T) {
	c := shadowCore(t, nil)
	pendingTurnInputs["NoSuchInput"] = "test"
	defer delete(pendingTurnInputs, "NoSuchInput")
	if got := c.lcTurn.inputProblems(); len(got) != 1 || got[0] != "pendingTurnInputs 登記了不存在的欄位 NoSuchInput" {
		t.Fatal(got)
	}
	if err := c.validate(); err == nil || !strings.Contains(err.Error(), "NoSuchInput") {
		t.Fatalf("core.validate must surface turn input drift, got %v", err)
	}
}
