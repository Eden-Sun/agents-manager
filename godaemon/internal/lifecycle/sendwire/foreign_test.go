package sendwire

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const notOurs = "run client was not built by this send wiring"

func refusedAsForeign(err error) bool { return err != nil && strings.Contains(err.Error(), notOurs) }

func TestEveryEntryRefusesAValidClientFromAnotherWiringWithoutTouchingEitherPane(t *testing.T) {
	t.Parallel()
	a, b := newEnv(t, ""), newEnv(t, "")
	b.herdr.SetScreen("pane", "> ")
	run := b.run(t)
	var bot db.Bot
	if err := b.store.Read(func(q db.CoreConn) (err error) {
		got, err := db.Fetch[db.Bot](testCtx, q, run.BotID)
		if got != nil {
			bot = *got
		}
		return err
	}); err != nil || bot.ID == "" {
		t.Fatal("no bot", err)
	}
	foreign, err := b.w.clientForRun(testCtx, run)
	if err != nil {
		t.Fatal(err)
	}
	w := a.w
	var cause error = ports.NewLcConflict("composer_busy", map[string]any{"run_id": run.ID})
	sendNow, panes := sendNowServices{w}, queueDelivery{w}
	entries := map[string]func() error{
		"aux.go agyInsertHost.DeliverQueued": func() error {
			_, err := agyInsertHost{w}.DeliverQueued(testCtx, foreign, run, bot, "hi")
			return err
		},
		"delivery.go deadPanes.PaneTargetStale": func() error {
			if !(deadPanes{w}).PaneTargetStale(testCtx, foreign, run) {
				return errors.New("a foreign client must read as a stale target")
			}
			return nil
		},
		"delivery.go promptGuard.FinalAgentPromptGuard": func() error {
			if reason, refuse := (promptGuard{w}).FinalAgentPromptGuard(testCtx, foreign, run, bot, "pane"); reason != "host_changed" || !refuse {
				return errors.New("a foreign client must be refused as host_changed, got " + reason)
			}
			return nil
		},
		"prompt.go promptRuns.PaneTargetStale": func() error {
			if !(promptRuns{w}).PaneTargetStale(testCtx, foreign, run) {
				return errors.New("a foreign client must read as a stale target")
			}
			return nil
		},
		"prompt.go promptRuns.ExecutionTarget": func() error {
			_, err := promptRuns{w}.ExecutionTarget(testCtx, foreign, run, bot)
			return err
		},
		"prompt.go composerDraft.Clear": func() error {
			return composerDraft{w}.Clear(testCtx, foreign, run, bot, "", false)
		},
		"prompt.go composerDraft.WithDraft": func() error {
			if got := (composerDraft{w}).WithDraft(testCtx, foreign, run, bot, cause); got != cause {
				return errors.New("a foreign client hands back the cause untouched")
			}
			return nil
		},
		"prompt.go deliveryExec.PlanDelivery": func() error {
			_, _, err := deliveryExec{w}.PlanDelivery(testCtx, foreign, run, bot, "send", false)
			return err
		},
		"prompt.go deliveryExec.ExecuteDelivery": func() error {
			_, err := deliveryExec{w}.ExecuteDelivery(testCtx, foreign, run, bot, "send", delivery.Plan{})
			return err
		},
		"prompt.go Wiring.applier": func() error {
			_, err := w.applier(foreign)
			return err
		},
		"prompt.go draftPanes.DraftPane": func() error {
			p := draftPanes{w}.DraftPane(foreign)
			r, ok := p.(refusedPane)
			if !ok || !refusedAsForeign(r.err) {
				return errors.New("a foreign client must be handed back as a refused pane")
			}
			_, rerr := p.ReadSnapshot(testCtx, "pane", "visible", 10)
			kerr := p.SendKeys(testCtx, "pane", []string{"Enter"})
			_, _, serr := p.PaneSize(testCtx, "pane")
			if !refusedAsForeign(rerr) || !refusedAsForeign(kerr) || !refusedAsForeign(serr) {
				return errors.New("every refused-pane method returns the ownership error")
			}
			return nil
		},
		"queue.go queueDelivery.DeliverQueuedPrompt": func() error {
			_, err := panes.DeliverQueuedPrompt(testCtx, foreign, run, bot, "hi", false)
			return err
		},
		"queue.go queueDelivery.ReadVisible": func() error {
			_, err := panes.ReadVisible(testCtx, foreign, "pane", 10)
			return err
		},
		"queue.go queueDelivery.ExecutionTarget": func() error {
			_, err := panes.ExecutionTarget(testCtx, foreign, run, bot)
			return err
		},
		"queue.go queueDelivery.AgentSendKeys": func() error {
			return panes.AgentSendKeys(testCtx, foreign, "pane", []string{"Enter"})
		},
		"queue.go sendNowServices.PrepareDelivery": func() error {
			ready, refused := sendNow.PrepareDelivery(testCtx, foreign, run, bot, "hi", delivery.Plan{}, false)
			if ready != nil || refused == nil || refused.Kind != queue.NotAttempted || refused.Reason != "host_unreadable" || !refused.Retry {
				return errors.New("a foreign client is refused as host_unreadable and retried")
			}
			return nil
		},
		"queue.go sendNowServices.TypeDeliveryText": func() error {
			_, err := sendNow.TypeDeliveryText(testCtx, foreign, run, bot, "hi", delivery.Ready{})
			return err
		},
		"queue.go sendNowServices.PressSubmit": func() error {
			return sendNow.PressSubmit(testCtx, foreign, delivery.Ready{})
		},
		"queue.go sendNowServices.RetrySubmitReady": func() error {
			_, err := sendNow.RetrySubmitReady(testCtx, foreign, "claude", "hi", delivery.Ready{})
			return err
		},
		"queue.go sendNowServices.SendNowLanded": func() error {
			if got := sendNow.SendNowLanded(testCtx, foreign, run, bot, "hi", delivery.Ready{}); got.Kind != queue.LandedUnknown || got.Delivered != (queue.Delivered{}) {
				return errors.New("a foreign client cannot prove a landing")
			}
			return nil
		},
		"queue.go sendNowServices.ConfirmSendNow": func() error {
			_, err := sendNow.ConfirmSendNow(testCtx, foreign, run, bot, "hi", delivery.Ready{})
			return err
		},
	}
	if len(entries) != 21 {
		t.Fatalf("21 entries, got %d", len(entries))
	}
	boolLike := map[string]bool{
		"delivery.go deadPanes.PaneTargetStale": true, "delivery.go promptGuard.FinalAgentPromptGuard": true,
		"prompt.go promptRuns.PaneTargetStale": true, "prompt.go composerDraft.WithDraft": true, "prompt.go draftPanes.DraftPane": true,
		"queue.go sendNowServices.PrepareDelivery": true, "queue.go sendNowServices.SendNowLanded": true,
	}
	for name, call := range entries {
		beforeA, beforeB := len(a.herdr.CallsSnapshot()), len(b.herdr.CallsSnapshot())
		err, done := driven(call, a, b)
		if !done {
			t.Errorf("%s did not return while both clocks were driven", name)
			continue
		}
		if boolLike[name] {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		} else if !refusedAsForeign(err) {
			t.Errorf("%s must refuse a foreign client by ownership, got %v", name, err)
		}
		if got := a.herdr.CallsSnapshot()[beforeA:]; len(got) != 0 {
			t.Errorf("%s: this wiring's herdr must see nothing: %+v", name, got)
		}
		if got := b.herdr.CallsSnapshot()[beforeB:]; len(got) != 0 {
			t.Errorf("%s: the other wiring's herdr must see nothing: %+v", name, got)
		}
	}
}

func TestOwnAcceptsOnlyItsOwnClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	mine, err := e.w.clientForRun(testCtx, e.run(t))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.w.own(mine); err != nil || got != mine {
		t.Fatalf("the wiring's own client is accepted: %v", err)
	}
	if (deadPanes{e.w}).PaneTargetStale(testCtx, mine, e.run(t)) {
		t.Fatal("the run's own pane is not stale")
	}
	var nilClient *paneClient
	for _, c := range []any{nil, nilClient, "pane"} {
		if _, err := e.w.own(c); !refusedAsForeign(err) {
			t.Fatalf("%T must be refused: %v", c, err)
		}
	}
}

func TestBuildRefusesTypedNilFoundations(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(in *Env){
		"Events":      func(in *Env) { in.Events = (*eventbus.Bus)(nil) },
		"Holds":       func(in *Env) { in.Holds = nil },
		"RT":          func(in *Env) { in.RT = nil },
		"Store":       func(in *Env) { in.Store = nil },
		"BgTasks":     func(in *Env) { rt := *in.RT; rt.BgTasks = (*portstest.FakeBgTasks)(nil); in.RT = &rt },
		"Clock":       func(in *Env) { rt := *in.RT; rt.Clock = (*portstest.FakeClock)(nil); in.RT = &rt },
		"BotLock":     func(in *Env) { rt := *in.RT; rt.BotLock = (*portstest.FakeBotLock)(nil); in.RT = &rt },
		"LocalFS":     func(in *Env) { rt := *in.RT; rt.LocalFS = (*portstest.FakeLocalFS)(nil); in.RT = &rt },
		"DBContext":   func(in *Env) { rt := *in.RT; rt.DBContext = (*portstest.FakeDBContext)(nil); in.RT = &rt },
		"RuntimeMeta": func(in *Env) { rt := *in.RT; rt.RuntimeMeta = (*portstest.FakeRuntimeMeta)(nil); in.RT = &rt },
	} {
		_, in := buildEnv(t, "")
		spoil(&in)
		if w, err := Build(in); w != nil || err == nil || !strings.HasPrefix(err.Error(), "sendwire.Build：") {
			t.Errorf("%s: a typed nil must be refused before any service is built: %v %v", name, w, err)
		}
	}
	_, in := buildEnv(t, "")
	if w, err := Build(in); err != nil || w == nil || w.Deferred == nil || w.LiveDebt == nil {
		t.Fatalf("a complete env builds every service: %v", err)
	}
}

func driven(call func() error, envs ...*env) (error, bool) {
	out := make(chan error, 1)
	go func() { out <- call() }()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case err := <-out:
			return err, true
		case <-deadline:
			return nil, false
		case <-time.After(time.Millisecond):
			for _, e := range envs {
				if c := e.w.env.RT.Clock.(*portstest.FakeClock); c.Waiters() > 0 {
					c.Advance(time.Second)
				}
			}
		}
	}
}
