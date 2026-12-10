package turnports

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

var _ ports.TurnControl = (*Control)(nil)
var _ ports.TurnControl = (*KeepWarm)(nil)

type fakes struct {
	mu    sync.Mutex
	calls []string
	relay prompt.RelaySrc
	err   error
	held  []bool
}

func (f *fakes) rec(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakes) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakes) StartBot(_ context.Context, bot ports.BotID) (ports.RunID, error) {
	f.rec("start:" + string(bot))
	return "r", f.err
}

func (f *fakes) StopBot(_ context.Context, bot ports.BotID) (bool, error) {
	f.rec("stop:" + string(bot))
	return true, f.err
}

func (f *fakes) InterruptTurn(_ context.Context, bot ports.BotID, expect *ports.TurnID) error {
	f.rec("interrupt:" + string(bot) + ":" + map[bool]string{true: "any", false: "one"}[expect == nil])
	return f.err
}

func (f *fakes) Prompt(_ context.Context, bot, text, crid string) (ports.PromptOut, error) {
	f.rec("prompt:" + bot + ":" + text + ":" + crid)
	return ports.PromptOut{TurnID: "t-plain"}, f.err
}

func (f *fakes) PromptExpectRun(_ context.Context, bot, text, crid, run string) (ports.PromptOut, error) {
	f.rec("prompt_expect:" + bot + ":" + text + ":" + crid + ":" + run)
	return ports.PromptOut{TurnID: "t-expect"}, f.err
}

func (f *fakes) PromptFromAPIQueueIfBusy(_ context.Context, bot, text, crid string, _ []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	f.mu.Lock()
	f.relay = relay
	f.mu.Unlock()
	f.rec("notice:" + bot + ":" + text + ":" + map[bool]string{true: "crid", false: "ulid"}[crid == "k"])
	return ports.PromptOut{}, f.err
}

func (f *fakes) Compact(_ context.Context, bot string, run *string) (prompt.LoginOut, error) {
	f.rec("compact:" + bot + ":" + deref(run))
	return prompt.LoginOut{}, f.err
}

func (f *fakes) PromptExpectRunLocked(_ context.Context, g ports.BotLockGuard, bot, text, crid, run string) (ports.PromptOut, error) {
	f.mu.Lock()
	f.held = append(f.held, g.Held() && string(g.BotID()) == bot)
	f.mu.Unlock()
	f.rec("locked_prompt:" + bot + ":" + text + ":" + crid + ":" + run)
	return ports.PromptOut{TurnID: "t-warm"}, f.err
}

func (f *fakes) CompactLocked(_ context.Context, g ports.BotLockGuard, bot string, run *string) (prompt.LoginOut, error) {
	f.mu.Lock()
	f.held = append(f.held, g.Held() && string(g.BotID()) == bot)
	f.mu.Unlock()
	f.rec("locked_compact:" + bot + ":" + deref(run))
	return prompt.LoginOut{}, f.err
}

func deref(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

func control(t *testing.T, f *fakes) *Control {
	t.Helper()
	c, err := NewControl(ControlDeps{Mode: ports.ModeReplay, Start: f, Stop: f, Interrupts: f, Prompts: f, Slash: f})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestControlRoutesEachOperationLikeAppTurnControl(t *testing.T) {
	f := &fakes{}
	c := control(t, f)
	crid, run := "c1", ports.RunID("r9")
	if r, err := c.StartBot(ctx, "b"); err != nil || r != "r" {
		t.Fatal(r, err)
	}
	if err := c.StopBot(ctx, "b", nil); err != nil {
		t.Fatal(err)
	}
	if turn, err := c.SendPrompt(ctx, ports.PromptRequest{BotID: "b", Text: "hi", ClientRequestID: &crid}); err != nil || turn != "t-plain" {
		t.Fatal(turn, err)
	}
	if turn, err := c.SendPrompt(ctx, ports.PromptRequest{BotID: "b", Text: "hi", ClientRequestID: &crid, ExpectedRunID: &run}); err != nil || turn != "t-expect" {
		t.Fatal(turn, err)
	}
	if err := c.CompactBot(ctx, "b", &run); err != nil {
		t.Fatal(err)
	}
	if err := c.CompactBot(ctx, "b", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Interrupt(ctx, "b", "why"); err != nil {
		t.Fatal(err)
	}
	key := "k"
	if err := c.QueueNotice(ctx, ports.NoticeRequest{BotID: "b", Text: "n", DedupeKey: &key}); err != nil {
		t.Fatal(err)
	}
	if err := c.QueueNotice(ctx, ports.NoticeRequest{BotID: "b", Text: "n"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"start:b", "stop:b", "prompt:b:hi:c1", "prompt_expect:b:hi:c1:r9", "compact:b:r9", "compact:b:-", "interrupt:b:any", "notice:b:n:crid", "notice:b:n:ulid"}
	if got := f.snapshot(); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	if f.relay.QueueClass != ports.QueueClassDaemonNotice || !f.relay.Daemon || f.relay.From == nil || *f.relay.From != "daemon" {
		t.Fatal(f.relay)
	}
}

func TestASendWithoutARequestIDGetsAFreshOne(t *testing.T) {
	f := &fakes{}
	if _, err := control(t, f).SendPrompt(ctx, ports.PromptRequest{BotID: "b", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	got := f.snapshot()[0]
	if len(got) <= len("prompt:b:hi:") || got[:len("prompt:b:hi:")] != "prompt:b:hi:" {
		t.Fatal(got)
	}
}

func TestLifecycleErrorsMapToTurnErrorsLikeRust(t *testing.T) {
	plain := errors.New("disk")
	for _, c := range []struct {
		in   error
		kind ports.TurnErrorKind
		msg  string
	}{
		{&ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, ports.TurnBotNotFound, "bot b was not found"},
		{&ports.LcError{Kind: ports.LcNotFound, Message: "run"}, ports.TurnFailed, "not found: run"},
		{&ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{"error": "x"}}, ports.TurnFailed, `{"error":"x"}`},
		{ports.NewLcConflict("busy", map[string]any{"bot_id": "b"}), ports.TurnBusy, `{"bot_id":"b","error":"conflict","reason":"busy"}`},
		{&ports.LcError{Kind: ports.LcUpstream, Message: "herdr down"}, ports.TurnUnavailable, "herdr down"},
		{&ports.LcError{Kind: ports.LcBad, Message: "empty"}, ports.TurnInvalidRequest, "empty"},
		{&ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "no"}}, ports.TurnInvalidRequest, `{"error":"no"}`},
		{&ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{"error": "u"}}, ports.TurnInvalidRequest, `{"error":"u"}`},
		{&ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "v"}}, ports.TurnInvalidRequest, `{"error":"v"}`},
		{ports.NewLcUncommitted("w", "r", "m", "d"), ports.TurnUnavailable, `{"detail":"d","error":"w","message":"m","retryable":true,"run_id":"r"}`},
		{&ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "maint"}}, ports.TurnUnavailable, `{"error":"maint"}`},
		{plain, ports.TurnFailed, "disk"},
	} {
		err := MapError("b", c.in)
		var te *ports.TurnError
		if !errors.As(err, &te) || te.Kind != c.kind || te.Error() != c.msg || !errors.Is(err, c.in) {
			t.Errorf("%v -> %#v", c.in, err)
		}
	}
	busy := ports.NewTurnError(ports.TurnBusy, "b", "x")
	if MapError("b", busy) != error(busy) {
		t.Fatal("a turn error passes through")
	}
}

func TestControlRefusesMissingDeps(t *testing.T) {
	f := &fakes{}
	var typedNil *fakes
	for name, d := range map[string]ControlDeps{
		"mode":      {Start: f, Stop: f, Interrupts: f, Prompts: f, Slash: f},
		"start":     {Mode: ports.ModeReplay, Stop: f, Interrupts: f, Prompts: f, Slash: f},
		"typed nil": {Mode: ports.ModeReplay, Start: f, Stop: f, Interrupts: f, Prompts: typedNil, Slash: f},
	} {
		if _, err := NewControl(d); !errors.Is(err, ErrMissingDeps) {
			t.Error(name, err)
		}
	}
	if _, err := NewKeepWarm(KeepWarmDeps{Control: control(t, f)}); !errors.Is(err, ErrMissingDeps) {
		t.Fatal(err)
	}
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');
`

type warmKit struct {
	warm  *KeepWarm
	f     *fakes
	locks *appstate.BotLocks
	store *db.CoreStore
}

func newWarm(t *testing.T, extra string) warmKit {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed+extra)
	f := &fakes{}
	locks := appstate.NewBotLocks()
	w, err := NewKeepWarm(KeepWarmDeps{Control: control(t, f), Locks: locks, Store: store, Locked: f})
	if err != nil {
		t.Fatal(err)
	}
	return warmKit{warm: w, f: f, locks: locks, store: store}
}

func isBusy(err error) bool {
	var te *ports.TurnError
	return errors.As(err, &te) && te.Kind == ports.TurnBusy
}

func TestKeepWarmSendsUnderTheBotLockWhenNothingIsInFlightOrQueued(t *testing.T) {
	k := newWarm(t, "")
	crid, run := "kw-1", ports.RunID("r")
	turn, err := k.warm.SendPrompt(ctx, ports.PromptRequest{BotID: "b", Text: "warm", ClientRequestID: &crid, ExpectedRunID: &run})
	if err != nil || turn != "t-warm" {
		t.Fatal(turn, err)
	}
	if err := k.warm.CompactBot(ctx, "b", &run); err != nil {
		t.Fatal(err)
	}
	if got := k.f.snapshot(); !slices.Equal(got, []string{"locked_prompt:b:warm:kw-1:r", "locked_compact:b:r"}) {
		t.Fatal(got)
	}
	if !slices.Equal(k.f.held, []bool{true, true}) {
		t.Fatal(k.f.held)
	}
	if err := k.warm.StopBot(ctx, "b", nil); err != nil || k.f.snapshot()[2] != "stop:b" {
		t.Fatal(err, k.f.snapshot())
	}
}

func TestKeepWarmRefusesWhenATurnIsInFlightOrQueued(t *testing.T) {
	run := ports.RunID("r")
	for name, extra := range map[string]string{
		"in flight": `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','c','r','web','in_flight','unknown','t');`,
		"queued":    `INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('t','c','web','queued','pending','t');`,
	} {
		k := newWarm(t, extra)
		_, sendErr := k.warm.SendPrompt(ctx, ports.PromptRequest{BotID: "b", Text: "warm", ExpectedRunID: &run})
		compactErr := k.warm.CompactBot(ctx, "b", &run)
		if !isBusy(sendErr) || !isBusy(compactErr) || len(k.f.snapshot()) != 0 {
			t.Error(name, sendErr, compactErr, k.f.snapshot())
		}
	}
}

func TestKeepWarmRechecksInFlightAndQueuedTurnsInsideTheBotLock(t *testing.T) {
	k := newWarm(t, "")
	run := ports.RunID("r")
	guard, err := k.locks.LockBot(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- k.warm.CompactBot(ctx, "b", &run) }()
	select {
	case err := <-done:
		t.Fatal("compact ran without waiting for the bot lock", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := k.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('late','c','web','queued','pending','t')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	guard.Unlock()
	if err := <-done; !isBusy(err) {
		t.Fatal(err)
	}
	if got := k.f.snapshot(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestKeepWarmNeedsThePlannedRunAndMapsSenderErrors(t *testing.T) {
	k := newWarm(t, "")
	var te *ports.TurnError
	if err := k.warm.CompactBot(ctx, "b", nil); !errors.As(err, &te) || te.Kind != ports.TurnInvalidRequest {
		t.Fatal(err)
	}
	k.f.err = ports.NewLcConflict("superseded_run", nil)
	run := ports.RunID("r")
	if _, err := k.warm.SendPrompt(ctx, ports.PromptRequest{BotID: "b", Text: "w", ExpectedRunID: &run}); !isBusy(err) {
		t.Fatal(err)
	}
	if guard, ok := k.locks.TryLockBot("b"); !ok {
		t.Fatal("the bot lock was not released after a failed send")
	} else {
		guard.Unlock()
	}
}

type lockOverride struct {
	ports.BotLock
	err error
}

func (l lockOverride) LockBot(_ context.Context, bot ports.BotID) (ports.BotLockGuard, error) {
	if l.err != nil {
		return nil, l.err
	}
	return l.BotLock.LockBot(context.Background(), bot)
}

func TestKeepWarmFailsClosedWhenTheLockOrTheRecheckFails(t *testing.T) {
	run := ports.RunID("r")
	k := newWarm(t, "")
	refused, err := NewKeepWarm(KeepWarmDeps{Control: k.warm.Control, Locks: lockOverride{BotLock: k.locks, err: errors.New("lock down")}, Store: k.store, Locked: k.f})
	if err != nil {
		t.Fatal(err)
	}
	var te *ports.TurnError
	if err := refused.CompactBot(ctx, "b", &run); !errors.As(err, &te) || len(k.f.snapshot()) != 0 {
		t.Fatal("a failed bot lock must not send", err, k.f.snapshot())
	}
	blind, err := NewKeepWarm(KeepWarmDeps{Control: k.warm.Control, Locks: lockOverride{BotLock: k.locks}, Store: k.store, Locked: k.f})
	if err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err := blind.CompactBot(gone, "b", &run); !errors.As(err, &te) || te.Kind != ports.TurnUnavailable || len(k.f.snapshot()) != 0 {
		t.Fatal("a recheck that cannot read the turns must not send", err, k.f.snapshot())
	}
}
