package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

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
	if _, _, err := c.rt.Transcripts.RemoteCodexRolloutRead(testCtx(t), "r1", "b1", "s1", nil, 1); err == nil {
		t.Fatal("the unported remote rollout read must be refused")
	}
}

func TestObserveWiringAssignsItsEventInputsAndTheSpoolLoop(t *testing.T) {
	c := shadowCore(t, nil)
	in := c.events.in
	if in.HookProcessor != c.lcObs.hooks || in.StatusProcessor != c.lcObs.hooks || in.Receipt != c.lcObs.hooks {
		t.Fatal("hook, statusline and receipt inputs must all reach the one observe runtime")
	}
	if in.DangerousRm != c.lcObs.unported || in.DangerousBlock != c.lcObs.unported || in.FalseBlocked != c.lcObs.unported ||
		in.ExternalTurns != c.lcObs.unported || in.Transcript != c.lcObs.unported {
		t.Fatal("the unported status reactions must be explicit refusals, not nil")
	}
	for _, name := range []string{"HookProcessor", "StatusProcessor", "Receipt", "DangerousRm", "DangerousBlock", "FalseBlocked", "ExternalTurns", "Transcript"} {
		if _, pending := pendingEventInputs[name]; pending {
			t.Errorf("%s is assigned but still listed in pendingEventInputs", name)
		}
	}
	n := 0
	for _, l := range c.loops {
		if l.name == "hook-spool-scanner" {
			n++
		}
	}
	if n != 1 || knownLoops["hook-spool-scanner"] != "W1C" {
		t.Fatalf("hook-spool-scanner must be registered once by W1C, got %d", n)
	}
	if settled, err := in.FalseBlocked.SettleFalseBlocked(testCtx(t), db.Run{ID: "r1"}); settled || !errors.Is(err, observewire.ErrUnported) {
		t.Fatalf("an unported settle must refuse, got %v %v", settled, err)
	}
	if c.lcObs.unported.Calls("observed_status::settle_false_blocked") != 1 {
		t.Fatal("the refusal was not counted")
	}
}

func TestObserveRuntimeRefusesUntilEveryPeerIsBound(t *testing.T) {
	c := shadowCore(t, nil)
	h := c.lcObs.hooks
	open := h.missing()
	if len(open) == 0 {
		t.Fatal("no peer is bound yet, the runtime cannot be complete")
	}
	for _, name := range open {
		if obsPeerOwners[name] == "" {
			t.Errorf("open peer %s has no owner listed", name)
		}
	}
	err := h.ProcessFor(testCtx(t), hookrecv.HookBody{}, nil)
	if !errors.Is(err, errObsNotWired) || !strings.Contains(err.Error(), open[0]) {
		t.Fatalf("a hook must be refused with the open peers named, got %v", err)
	}
	if err := h.ProcessLocked(testCtx(t), nil, hookrecv.HookBody{}); !errors.Is(err, errObsNotWired) {
		t.Fatalf("a statusline must be refused, got %v", err)
	}
	if r, err := h.ClaudeWorkingReport(testCtx(t), db.Run{}); r != observed.ReportUnknown || !errors.Is(err, errObsNotWired) {
		t.Fatalf("a receipt read must report unknown, got %v %v", r, err)
	}
	if h.rt != nil {
		t.Fatal("a partial runtime was built")
	}
	if c.deny.Calls() != 0 {
		t.Fatalf("wiring reached the outside world %d times", c.deny.Calls())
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
	if open := h.missing(); len(open) != 0 {
		t.Fatalf("the test binds every peer, still open: %v", open)
	}
	rt, err := h.runtime()
	if err != nil {
		t.Fatal(err)
	}
	again, err := h.runtime()
	if err != nil || again != rt {
		t.Fatalf("the runtime must be built once, got %p then %p (%v)", rt, again, err)
	}
	var problems []string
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
}

func TestEveryObservePeerHasAnOwnerAndIsChecked(t *testing.T) {
	c := shadowCore(t, nil)
	open := c.lcObs.hooks.missing()
	fields := reflect.TypeOf(obsPeers{})
	var want []string
	for i := 0; i < fields.NumField(); i++ {
		if name := fields.Field(i).Name; name != "mu" && name != "remoteHomes" {
			want = append(want, name)
		}
	}
	sort.Strings(want)
	var peers []string
	for _, name := range open {
		if !strings.HasPrefix(name, "rt.") {
			peers = append(peers, name)
		}
	}
	if !reflect.DeepEqual(peers, want) {
		t.Fatalf("every peer field must be checked before the runtime is built:\n open=%v\n want=%v", peers, want)
	}
	for name := range obsPeerOwners {
		if name != "lcPoll" && !strings.HasPrefix(name, "rt.") && !slices.Contains(want, name) {
			t.Errorf("obsPeerOwners lists %s, which is not a peer", name)
		}
	}
}

func TestTheSpoolLoopHandsTheProcessorToSpoolReplay(t *testing.T) {
	c := shadowCore(t, nil)
	ctx, cancel := context.WithCancel(testCtx(t))
	cancel()
	obsSpoolScanner(c)(ctx)
	c.lcPoll.peers.mu.RLock()
	got := c.lcPoll.peers.processor
	c.lcPoll.peers.mu.RUnlock()
	if got != c.lcObs.hooks {
		t.Fatalf("spoolreplay must replay through the observe runtime, got %v", got)
	}
}

func TestObserveWiringBuildsOneTrackerSetPerCore(t *testing.T) {
	a, b := shadowCore(t, nil), shadowCore(t, nil)
	if a.lcObs.compacting == b.lcObs.compacting || a.lcObs.paused == b.lcObs.paused || a.lcObs.unported == b.lcObs.unported ||
		a.lcObs.peers == b.lcObs.peers || a.lcObs.hooks == b.lcObs.hooks {
		t.Fatal("two cores share observe state")
	}
}

func TestShadowRunStartsTheSpoolScannerAndJoinsItOnShutdown(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	c.start(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(c.state.Background.Unfinished(), "hook-spool-scanner") {
		if time.Now().After(deadline) {
			t.Fatalf("hook-spool-scanner did not start, running = %v", c.state.Background.Unfinished())
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("running after start: %v", c.state.Background.Unfinished())
	bound := func() bool {
		c.lcPoll.peers.mu.RLock()
		defer c.lcPoll.peers.mu.RUnlock()
		return c.lcPoll.peers.processor == c.lcObs.hooks
	}
	for !bound() {
		if time.Now().After(deadline) {
			t.Fatal("the running scanner did not bind the observe runtime as spoolreplay's processor")
		}
		time.Sleep(10 * time.Millisecond)
	}
	left := c.shutdown(nil)
	t.Logf("left after shutdown: %v", left)
	if len(left) != 0 {
		t.Fatalf("shutdown left %v running", left)
	}
	if c.deny.Calls() != 0 {
		t.Logf("shadow ports refused %d outside calls", c.deny.Calls())
	}
}
