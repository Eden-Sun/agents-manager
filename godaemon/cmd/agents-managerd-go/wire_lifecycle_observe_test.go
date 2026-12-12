package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestObserveWiringOwnsTheCaptureParserAndItsTrackers(t *testing.T) {
	c := shadowCore(t, nil)
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if c.rt.CaptureParser == nil || c.rt.CaptureParser.PortMode() != ports.ModeReplay {
		t.Fatalf("the capture parser must be wired in the runtime set's mode, got %v", c.rt.CaptureParser)
	}
	if c.rt.TurnClose == nil || c.rt.TurnClose != ports.TurnCloseServices(c.lcTurn.turnClose) {
		t.Fatalf("the hook processor must close turns through W1E's turnclose.Services, got %v", c.rt.TurnClose)
	}
	if c.events.in.HookProcessor != c.lcObs.hooks || c.events.in.StatusProcessor != c.lcObs.hooks || c.events.in.Receipt != c.lcObs.hooks {
		t.Fatal("events must reach the one hookproc.Processor and observed.Tracker through lcObs.hooks")
	}
	for _, name := range []string{"HookProcessor", "StatusProcessor", "Receipt"} {
		if _, pending := pendingEventInputs[name]; pending {
			t.Errorf("events.in.%s is wired but still listed in pendingEventInputs", name)
		}
	}
	if c.rt.Transcripts == nil || c.rt.Transcripts.PortMode() != ports.ModeReplay {
		t.Fatalf("transcript access must be wired in the runtime set's mode, got %v", c.rt.Transcripts)
	}
	for _, name := range []string{"CaptureParser", "Transcripts"} {
		if _, pending := pendingPorts[name]; pending {
			t.Errorf("%s is wired but still listed in pendingPorts", name)
		}
	}
	if !c.rt.CaptureParser.StillBusy("✻ Thinking… (3s · esc to interrupt)\n") {
		t.Fatal("the wired parser does not apply the claude rules")
	}
	w := c.lcObs
	if problems := nilFields(reflect.ValueOf(w), "lcObs", true); len(problems) != 0 {
		t.Fatalf("observe wiring has holes: %v", problems)
	}
	if !w.screen.ComposerVisible("hello\n────────\n❯ \n────────\n  ⏵⏵ accept edits on") {
		t.Fatal("the observed screen does not reach the claude composer rules")
	}
	if _, _, err := c.rt.Transcripts.RemoteCodexRolloutRead(context.Background(), "r1", "b1", "s1", nil, 1); err == nil {
		t.Fatal("the unported remote rollout read must be refused")
	}
}

func TestObserveWiringBuildsOneTrackerSetPerCore(t *testing.T) {
	a, b := shadowCore(t, nil), shadowCore(t, nil)
	if a.lcObs.compacting == b.lcObs.compacting || a.lcObs.paused == b.lcObs.paused || a.lcObs.unported == b.lcObs.unported ||
		a.lcObs.peers == b.lcObs.peers || a.lcObs.hooks == b.lcObs.hooks {
		t.Fatal("two cores share observe state")
	}
	if a.deny.Calls() != 0 {
		t.Fatalf("wiring reached the outside world %d times", a.deny.Calls())
	}
}

func TestObserveRuntimeRefusesUntilEveryHardDependencyIsAssigned(t *testing.T) {
	c := shadowCore(t, nil)
	h := c.lcObs.hooks
	err := h.ProcessFor(context.Background(), hookrecv.HookBody{}, nil)
	if !errors.Is(err, errObsNotWired) {
		t.Fatalf("a hook must be refused on a core with no peers, got %v", err)
	}
	required := []string{
		"queue", "nudges", "owed", "keepWarm", "cacheClock", "loss", "interrupts", "background", "alerts",
		"messages", "progress", "rt.EventSink", "rt.TurnClose", "rt.PaneProbe",
	}
	if !reflect.DeepEqual(obsRequired, required) {
		t.Fatalf("obsRequired = %v, want %v", obsRequired, required)
	}
	if c.rt.EventSink == nil || c.rt.PaneProbe == nil {
		t.Fatal("W8 assigns rt.EventSink and W6 assigns rt.PaneProbe in the shadow assembly")
	}
	if c.rt.TurnClose == nil {
		t.Fatal("W1E assigns rt.TurnClose in the shadow assembly")
	}
	open := []string{
		"queue", "nudges", "owed", "loss", "interrupts", "background", "alerts",
		"messages", "progress",
	}
	if want := "缺 " + strings.Join(open, "、"); !strings.Contains(err.Error(), want) {
		t.Errorf("the refusal must name exactly the open dependencies %q: %v", want, err)
	}
	bindEveryObservePeer(t, c)
	probe := c.rt.PaneProbe
	c.rt.PaneProbe = nil
	if err := h.ProcessFor(context.Background(), hookrecv.HookBody{}, nil); !errors.Is(err, errObsNotWired) || !strings.Contains(err.Error(), "缺 rt.PaneProbe") {
		t.Fatalf("a hook must be refused while rt.PaneProbe is open, got %v", err)
	}
	c.rt.PaneProbe = probe
	c.rt.TurnClose = nil
	err = h.ProcessFor(context.Background(), hookrecv.HookBody{}, nil)
	if !errors.Is(err, errObsNotWired) || !strings.Contains(err.Error(), "缺 rt.TurnClose") {
		t.Fatalf("a hook must be refused with the one open dependency named, got %v", err)
	}
	if err := h.ProcessLocked(context.Background(), nil, hookrecv.HookBody{}); !errors.Is(err, errObsNotWired) {
		t.Fatalf("a statusline must be refused, got %v", err)
	}
	if r, err := h.ClaudeWorkingReport(context.Background(), db.Run{}); r != observed.ReportUnknown || !errors.Is(err, errObsNotWired) {
		t.Fatalf("a receipt read must report unknown, got %v %v", r, err)
	}
	if h.rt != nil {
		t.Fatal("a partial runtime was built")
	}
}

func TestObserveMissingListsEveryStandInWithItsOwner(t *testing.T) {
	c := shadowCore(t, nil)
	h := c.lcObs.hooks
	r := h.resolve()
	if again := h.resolve(); again.quotas != r.quotas || again.agyBusy != r.agyBusy || again.relays != r.relays {
		t.Fatal("the stand-in singletons must be built once per core")
	}
	missing := c.lcObs.Missing()
	want := []string{
		"agyBusy", "alerts", "apiErrors", "asks", "background", "backgroundHook", "blocked", "child", "claims",
		"hostHomes", "hosts", "identities", "interrupts", "limitHits", "limits", "loss", "messages",
		"notices", "nudges", "owed", "permission", "progress", "queue", "quotaIDs", "quotas", "reconcile", "relays",
		"remoteHomes", "sessions", "statusline", "tools",
	}
	if !reflect.DeepEqual(missing, want) {
		t.Fatalf("Missing() = %v, want %v", missing, want)
	}
	for _, name := range missing {
		if obsFallbackNotes[name] == "" {
			t.Errorf("missing %s has no owner note", name)
		}
	}
	if c.deny.Calls() != 0 {
		t.Fatalf("resolving reached the outside world %d times", c.deny.Calls())
	}
}

func TestObserveTakesTheTurnDomainsCacheClockAndKeepWarm(t *testing.T) {
	c := shadowCore(t, nil)
	ledger, warm := c.lcTurn.ledger, c.lcTurn.keepWarm
	if ledger == nil || warm == nil {
		t.Fatal("W1E must build the one cache clock and keep-warm service")
	}
	r := c.lcObs.hooks.resolve()
	if r.cacheClock != ledger || r.keepWarm != observewire.WarmCompacts(warm) {
		t.Fatalf("observe must use W1E's instances, got cacheClock=%p keepWarm=%v", r.cacheClock, r.keepWarm)
	}
	for _, name := range c.lcObs.Missing() {
		if name == "cacheClock" || name == "keepWarm" {
			t.Errorf("%s is handed in by W1E but still listed as missing", name)
		}
	}
	if !slices.Contains(obsRequired, "cacheClock") || !slices.Contains(obsRequired, "keepWarm") {
		t.Fatalf("cacheClock and keepWarm must stay hard dependencies: %v", obsRequired)
	}

	full := shadowCore(t, nil)
	bindEveryObservePeer(t, full)
	full.lcObs.peers.bindTurn(full.lcTurn.ledger, full.lcTurn.keepWarm)
	rt, err := full.lcObs.hooks.runtime()
	if err != nil {
		t.Fatal(err)
	}
	if rt.processor.CacheClock != full.lcTurn.ledger {
		t.Fatal("the hook processor must record statuslines on the clock keep-warm reads")
	}

	for _, name := range []string{"cacheClock", "keepWarm"} {
		t.Run("without "+name, func(t *testing.T) {
			c := shadowCore(t, nil)
			bindEveryObservePeer(t, c)
			c.lcObs.peers.bindTurn(c.lcTurn.ledger, c.lcTurn.keepWarm)
			p := c.lcObs.peers
			p.mu.Lock()
			if name == "cacheClock" {
				p.cacheClock = nil
			} else {
				p.keepWarm = nil
			}
			p.mu.Unlock()
			_, err := c.lcObs.hooks.runtime()
			if !errors.Is(err, errObsNotWired) || !strings.HasSuffix(err.Error(), "\n缺 "+name) {
				t.Fatalf("pulling %s must refuse with exactly it named, got %v", name, err)
			}
			if c.lcObs.hooks.rt != nil {
				t.Fatal("a partial runtime was built")
			}
		})
	}
}

func bindEveryObservePeer(t *testing.T, c *core) {
	t.Helper()
	p := c.lcObs.peers
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hosts = struct{ observewire.HostGate }{}
	p.sessions = struct{ observewire.Sessions }{}
	p.identities = struct{ observewire.Identities }{}
	p.remoteHomes = struct{ observewire.RemoteHomes }{}
	p.hostHomes = struct{ observewire.HostHomes }{}
	p.tools = struct{ observewire.HostToolsTable }{}
	p.queue = struct{ observewire.QueueFlusher }{}
	p.keepWarm = struct{ observewire.WarmCompacts }{}
	p.loss = struct{ observewire.ContextLoss }{}
	p.nudges = struct{ observewire.ResumeNudges }{}
	p.reconcile = struct{ observewire.DeferredPasses }{}
	p.claims = struct{ observewire.ClaimChecker }{}
	p.owed = struct{ observewire.OwedSettler }{}
	p.limits = struct{ observewire.LimitClearer }{}
	p.notices = struct {
		observewire.CodexNoticeScheduler
	}{}
	p.background = struct{ observewire.BackgroundJobs }{}
	p.blocked = struct{ observewire.BlockedReasons }{}
	p.alerts = struct{ observewire.ChildAlerts }{}
	p.messages = struct{ observewire.MessageEvents }{}
	p.progress = struct{ observewire.ProgressArmer }{}
	p.interrupts = struct{ hookproc.Interrupts }{}
	p.quotaIDs = struct{ quota.Identities }{}
	p.quotas = &quota.Store{}
	p.agyBusy = &agybusy.Tracker{}
	p.relays = agentrelay.New(c.rt.Clock)
	p.cacheClock = &cacheclock.Clock{}
	log := portstest.NewCallLog()
	c.rt.EventSink = portstest.NewFakeEventSink(log)
	c.rt.TurnClose = portstest.NewFakeTurnCloseServices(log)
	c.rt.PaneProbe = portstest.NewFakePaneProbe()
}

func TestObserveRuntimeIsBuiltOnceWithNoNilDependency(t *testing.T) {
	c := shadowCore(t, nil)
	bindEveryObservePeer(t, c)
	h := c.lcObs.hooks
	if open := c.lcObs.Missing(); !reflect.DeepEqual(open, []string{"apiErrors", "asks", "backgroundHook", "child", "limitHits", "permission", "statusline"}) {
		t.Fatalf("the test binds every peer, still open: %v", open)
	}
	rt, err := h.runtime()
	if err != nil {
		t.Fatal(err)
	}
	r := h.resolve()
	var problems []string
	problems = append(problems, depsFields(reflect.ValueOf(h.hookDeps(r)), "hookDeps")...)
	problems = append(problems, depsFields(reflect.ValueOf(h.observedDeps(r)), "observedDeps")...)
	problems = append(problems, depsFields(reflect.ValueOf(h.transcriptDeps(r)), "transcriptDeps")...)
	problems = append(problems, depsFields(reflect.ValueOf(h.clients(r)), "clients")...)
	problems = append(problems, nilFields(reflect.ValueOf(rt.processor), "processor", false)...)
	problems = append(problems, nilFields(reflect.ValueOf(rt.tracker), "tracker", false)...)
	problems = append(problems, nilFields(reflect.ValueOf(rt.transcript), "transcript", true)...)
	var real []string
	for _, p := range problems {
		if p != "transcript.Hook 是 nil" {
			real = append(real, p)
		}
	}
	if len(real) != 0 {
		t.Fatalf("the observe runtime has nil dependencies:\n%s", strings.Join(real, "\n"))
	}
	if again, err := h.runtime(); err != nil || again != rt {
		t.Fatalf("the runtime must be built once, got %p then %p (%v)", rt, again, err)
	}
}

func TestEveryObservePeerHasAnOwnerNote(t *testing.T) {
	fields := reflect.TypeOf(obsPeers{})
	for i := 0; i < fields.NumField(); i++ {
		if name := fields.Field(i).Name; name != "mu" && obsFallbackNotes[name] == "" {
			t.Errorf("peer %s has no note for when it is missing", name)
		}
	}
	for _, name := range append(append([]string{}, obsRequired...), obsUnported2540...) {
		if obsFallbackNotes[name] == "" {
			t.Errorf("%s has no owner note", name)
		}
	}
}
