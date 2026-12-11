package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projecthooks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projectrelocate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
)

func TestTheAPICoreRuntimeUsesTheRealViewsRelocatorAndProjectHooks(t *testing.T) {
	c := shadowCore(t, nil)
	rt := c.api.runtime
	if rt.Store != c.store || rt.Locks != c.rt.BotLock {
		t.Fatal("the API core shares the core store and bot locks")
	}
	if in, ok := rt.Inbox.(hookinbox.Inbox); !ok || in.DB != c.store {
		t.Fatalf("hook inbox %T", rt.Inbox)
	}
	v, ok := rt.Views.(stateview.Views)
	if !ok || v.Store != c.store {
		t.Fatalf("views %T", rt.Views)
	}
	r, ok := rt.Relocator.(projectrelocate.Relocator)
	if !ok || r.Store != c.store || r.Locks != c.rt.BotLock || r.LocalHome == nil {
		t.Fatalf("relocator %T %+v", rt.Relocator, r)
	}
	if h, ok := rt.Projects.(projecthooks.Hooks); !ok || h.Store != c.store {
		t.Fatalf("project hooks %T", rt.Projects)
	}
	if err := apicore.Configure(rt); err != nil {
		t.Fatalf("the assembled runtime satisfies Configure: %v", err)
	}
}

func wantPortUnavailable(t *testing.T, name string, err error, what string) {
	t.Helper()
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable || !strings.Contains(pe.Message, what) {
		t.Fatalf("%s: want %s unavailable, got %v", name, what, err)
	}
}

func TestEveryUnwiredAPIPortRefusesWithUnavailable(t *testing.T) {
	ctx := context.Background()
	u := apiUnwired{}
	s := apiStateSources{}
	for name, c := range map[string]struct {
		err  error
		what string
	}{
		"StopBot":              {func() error { _, err := u.StopBot(ctx, "b"); return err }(), "Stopper"},
		"InterruptTurn":        {u.InterruptTurn(ctx, "b", nil), "Stopper"},
		"AbortTurns":           {func() error { _, err := u.AbortTurns(ctx, "b", nil); return err }(), "Stopper"},
		"SendQueuedNow":        {u.SendQueuedNow(ctx, "b", nil), "QueuedSender"},
		"WithdrawTurn":         {func() error { _, err := u.WithdrawTurn(ctx, "t"); return err }(), "Withdrawer"},
		"WithdrawTurnBySender": {u.WithdrawTurnBySender(ctx, "t", "x"), "Withdrawer"},
		"AbandonTurn":          {u.AbandonTurn(ctx, "t"), "Abandoner"},
		"PromptFromAPI": {func() error {
			_, err := u.PromptFromAPI(ctx, "b", "x", "c", nil, prompt.RelaySrc{}, false, nil)
			return err
		}(), "Prompter"},
		"PromptFromAPIQueueIfBusy": {func() error {
			_, err := u.PromptFromAPIQueueIfBusy(ctx, "b", "x", "c", nil, prompt.RelaySrc{}, false, nil)
			return err
		}(), "Prompter"},
		"PromptStartingOrQueue": {func() error {
			_, err := u.PromptStartingOrQueue(ctx, "b", "x", "c", nil, prompt.RelaySrc{}, false)
			return err
		}(), "StartingPrompter"},
		"SubmitComposerDraft": {func() error { _, err := u.SubmitComposerDraft(ctx, "b", "d", "c"); return err }(), "DraftSubmitter"},
		"SendKeys":            {u.SendKeys(ctx, "b", nil, nil), "Typist"},
		"SendTextRecorded":    {func() error { _, err := u.SendTextRecorded(ctx, "b", "x", true, nil, true); return err }(), "Typist"},
		"ComposerDraft":       {func() error { _, err := u.ComposerDraft(ctx, "b"); return err }(), "DraftReader"},
		"CreateProject":       {u.CreateProject(ctx, apicore.NewProjectCfg{}), "ConfigWriter"},
		"PatchProject":        {u.PatchProject(ctx, "p", apicore.ProjectPatch{}), "ConfigWriter"},
		"RestoreProjectPath":  {u.RestoreProjectPath(ctx, "p", apicore.Relocation{}), "ConfigWriter"},
		"DeleteProject":       {u.DeleteProject(ctx, "p", nil), "ConfigWriter"},
		"DeleteBot":           {u.DeleteBot(ctx, "b"), "ConfigWriter"},
		"CreateBot":           {func() error { _, err := u.CreateBot(ctx, "p", apicore.NewBotCfg{}); return err }(), "ConfigWriter"},
		"PatchBot":            {u.PatchBot(ctx, "b", apicore.BotPatch{}), "ConfigWriter"},
		"RemoteCanonicalDir":  {func() error { _, _, err := u.RemoteCanonicalDir(ctx, "h", "/p"); return err }(), "Hosts"},
		"Baseline":            {func() error { _, err := u.Baseline(ctx); return err }(), "BaselineSource"},
		"Sources.Config":      {func() error { _, err := s.Config(ctx); return err }(), "stateview.Sources"},
		"Sources.Previews":    {func() error { _, err := s.Previews(ctx); return err }(), "stateview.Sources"},
		"Sources.RunValue":    {func() error { _, err := s.RunValue(ctx, dbBot(), nil, nil); return err }(), "stateview.Sources"},
		"Sources.Top":         {func() error { _, err := s.Top(ctx); return err }(), "stateview.Sources"},
	} {
		wantPortUnavailable(t, name, c.err, c.what)
	}
	if u.BotEntryJSON(ctx, "p", "b") != nil {
		t.Fatal("an unwired config has no bot entry")
	}
	u.WakeInbox()
	u.OfferStatusline(hookrecv.HookBody{})
	if s.Connected() || s.BotConnected(ctx, dbBot(), "local") || s.LaunchStale(dbBot(), dbRun()) || s.Deferred("b") || s.LocalShimStale("b", true) {
		t.Fatal("unwired state sources never claim a connection, staleness or a deferral")
	}
	if rev, known := s.PolicyRevNow(dbBot(), nil, false); known || rev != "" {
		t.Fatal("an unwired policy revision is unknown, never a drift")
	}
}

func TestTheStateViewRefusesUntilItsSourcesAreWired(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	_, err := c.api.runtime.Views.StateJSON(ctx)
	wantPortUnavailable(t, "StateJSON", err, "stateview.Sources")
	_, err = c.api.runtime.Views.HostBaseline(ctx)
	wantPortUnavailable(t, "HostBaseline", err, "BaselineSource")
}

func TestAPICoreEventsReachTheSharedBus(t *testing.T) {
	c := shadowCore(t, nil)
	before := c.bus.CurrentSeq()
	c.api.runtime.Emit("bot_changed", map[string]any{"bot_id": "b1"})
	events, ok := c.bus.Backlog(before)
	if !ok || len(events) != 1 || events[0].Kind != "bot_changed" || !strings.Contains(string(events[0].Data()), `"b1"`) {
		t.Fatalf("events %v ok=%v", events, ok)
	}
}

func dbBot() db.Bot { return db.Bot{ID: "b", Kind: "claude"} }
func dbRun() db.Run { return db.Run{ID: "r", BotID: "b", State: "running"} }

type configuredStateSources struct{ apiStateSources }

func (configuredStateSources) Config(context.Context) (stateview.Config, error) {
	return stateview.Config{}, nil
}

func TestTheStateViewPastAWiredConfigStillRefusesInsteadOfPanicking(t *testing.T) {
	c := shadowCore(t, nil)
	v := stateview.Views{Builder: stateview.Builder{Store: c.store, Sources: configuredStateSources{}}, Baseline: apiUnwired{}}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("an unwired state source panicked once Config succeeded: %v", r)
		}
	}()
	_, err := v.StateJSON(context.Background())
	wantPortUnavailable(t, "StateJSON past Config", err, "stateview.Sources")
}
