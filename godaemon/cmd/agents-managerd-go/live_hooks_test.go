//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type liveHookLog struct {
	mu       sync.Mutex
	messages []string
}

func (l *liveHookLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *liveHookLog) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	line := r.Message
	r.Attrs(func(a slog.Attr) bool { line += " " + fmt.Sprint(a.Value.Any()); return true })
	l.messages = append(l.messages, line)
	return nil
}
func (l *liveHookLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *liveHookLog) WithGroup(string) slog.Handler      { return l }
func (l *liveHookLog) unwired() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range l.messages {
		if strings.Contains(s, "not wired") || strings.Contains(s, "not_wired") || strings.Contains(s, "尚未接線") || strings.Contains(s, "接線缺口") {
			out = append(out, s)
		}
	}
	return out
}

func liveHooksCore(t *testing.T) (*core, *modeTestSideEffects) {
	t.Helper()
	dir, _ := testdb.Fresh(t, "")
	shareRoot := filepath.Join(dir, "share-fixture")
	if err := os.MkdirAll(shareRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(fmt.Sprintf("[share]\nfolders_root = %q\n", shareRoot)), 0600); err != nil {
		t.Fatal(err)
	}
	conn, store, release, err := db.OpenLiveCore(dir)
	if err != nil {
		t.Fatal(err)
	}
	opts := options{live: true, dataDir: dir, configDir: dir, mode: ports.ModeLive, serveAPI: true, port: 45678, exe: "/fake/daemon", state: appstate.New("")}
	c := assembleCore(opts, "fakeinstance", conn, store)
	c.closeLive = release
	t.Cleanup(c.closeResources)
	t.Cleanup(releaseRouteRuntimes)
	c.rt = newRuntimeSet(c)
	out := &modeTestSideEffects{}
	c.outbound.http, c.outbound.ssh, c.outbound.push, c.outbound.stdio = out, out, out, out
	c.outbound.deployGit, c.outbound.deployActions = out, out
	c.outbound.listen = func(context.Context, netip.AddrPort, bool) (net.Listener, error) {
		return nil, errors.New("test listener")
	}
	log := portstest.NewCallLog()
	c.rt.HostExec = modeTestHostExec{portstest.NewFakeHostExecPort(log)}
	c.rt.HerdrPort = modeTestHerdr{portstest.NewFakeHerdrPort(log)}
	c.rt.PaneProbe = modeTestPaneProbe{portstest.NewFakePaneProbe()}
	closeMaintenanceOnCleanup(t, c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	if err := c.validate(); err != nil {
		t.Fatalf("live wiring validation: %v", err)
	}
	c.state.Stop()
	return c, out
}

func TestLiveHostHooksReachTheirWiredServices(t *testing.T) {
	capture := &liveHookLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(previous) })
	c, out := liveHooksCore(t)
	h := hostConnHooks{p: c.hosts.conns.peers, c: c}
	if missing := h.p.missing(); len(missing) != 0 {
		t.Fatalf("host peers: %v", missing)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fence := ports.HostFence{HostID: "fake-host", Generation: 1}
	h.HostChanged(ctx, fence)
	h.BaselineDetected(ctx, "fake-host", fence, "fake-time")
	h.ForgetHostObservations(ctx, "fake-host")
	h.HostRemoved(ctx, "fake-host")
	if err := h.Reconcile(ctx, "fake-host"); errors.Is(err, errReconcileUnwired) {
		t.Fatal(err)
	}
	h.RearmRelay(ctx, "fake-host")
	h.BeforeDetect(ctx, "fake-host")
	h.BeforeTighten(ctx, "fake-host")
	h.AfterTighten(ctx, "fake-host")
	h.Autostart(ctx, "fake-host", false)
	if got := capture.unwired(); len(got) != 0 {
		t.Fatalf("unwired hooks: %v", got)
	}
	if out.count.Load() != 0 || c.deny.Calls() != 0 {
		t.Fatalf("effects %d deny %d", out.count.Load(), c.deny.Calls())
	}
}

func TestLiveAPIAndSupervisorHooksReachTheirWiredServices(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "core,bot-ops")
	capture := &liveHookLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(previous) })
	c, out := liveHooksCore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	check := func(name string, err error) {
		t.Helper()
		if err != nil && (strings.Contains(err.Error(), "not wired") || strings.Contains(err.Error(), "not_wired")) {
			t.Errorf("%s: %v", name, err)
		}
		var lc *ports.LcError
		if errors.As(err, &lc) && lc.Body["reason"] == "not_wired" {
			t.Errorf("%s: %v", name, err)
		}
	}
	l := supervisorSetup(c).Lifecycle()
	check("start", l.StartBot(ctx, "fake-bot"))
	check("stop", l.StopBot(ctx, "fake-bot"))
	check("prompt", l.PromptControlPlane(ctx, "fake-bot", "fake", "fake", "fake"))
	if gaps := c.herdrNotifyGaps(); len(gaps) != 0 {
		t.Errorf("herdr notify: %v", gaps)
	}
	if gaps := c.herdrResumeGaps(); len(gaps) != 0 {
		t.Errorf("herdr resume: %v", gaps)
	}
	_, err := c.herdrResumeWake(ctx, "fake-bot", "fake")
	check("herdr wake", err)
	_, err = c.herdrNotify(ctx, "fake-bot", "fake", "fake")
	check("herdr notify", err)
	_, _, err = c.sup.w.Probes.ReleaseTriageHealthProbe(ctx)
	check("triage", err)
	if errors.Is(err, supwire.ErrNotPorted) {
		t.Errorf("triage: %v", err)
	}
	_, err = c.sup.w.Probes.DeployBehind(ctx)
	check("deploy", err)
	if errors.Is(err, supwire.ErrNotPorted) {
		t.Errorf("deploy: %v", err)
	}
	sink := apibotSink{c}
	_, err = sink.Emit(ctx, ports.EventEnvelope{})
	check("event sink", err)
	check("bot status", sink.BotStatusChanged(ctx, "fake-bot"))
	(apibotEvents{c: c, peers: c.apibot.peers}).EmitMessageAdded(ctx, "fake-bot", db.Message{ID: "fake-message"})
	(promoteDeps{c: c}).InsertSystemNote(ctx, "fake-bot", "fake")
	check("turn event", c.rt.TurnEvents.TurnChanged(ctx, "fake-turn"))
	check("bot read", c.botReadSeen(ctx, map[string]any{"bot_id": "fake-bot"}))
	apiRelayBackground{c}.Refresh(ctx, "fake-run", "fake")
	support := apiRelaySupport{c: c}
	for _, route := range []string{relayRoutePane, relayRouteClaim, relaySpawnPrefix + "begin"} {
		if gap := support.RouteGap(route); gap != "" {
			t.Errorf("%s: %s", route, gap)
		}
	}
	for _, item := range support.PretrustForStart(ctx, "fake-bot", "codex", nil, "fake-host", "/fake") {
		if strings.Contains(item, "not wired") {
			t.Error(item)
		}
	}
	support.ScheduleDeferredPass("fake-host")
	support.RequestImmediatePass("fake-host")
	hooks := apiRelayHooks{c: c}
	hooks.ArmProgress(ctx, "fake-run", "fake-bot", "fake-turn")
	hooks.SweepDeadPanes(ctx)
	if got := capture.unwired(); len(got) != 0 {
		t.Fatalf("unwired hooks: %v", got)
	}
	if out.count.Load() != 0 || c.deny.Calls() != 0 {
		t.Fatalf("effects %d deny %d", out.count.Load(), c.deny.Calls())
	}
}

func TestLiveRunnerHooksReachTheirWiredServices(t *testing.T) {
	capture := &liveHookLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(previous) })
	c, out := liveHooksCore(t)
	w := &reconcileWorld{c: c, live: c.run.reconcile.live}
	turns := reconcileTurns{w}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w.ResumeAfterBoot(ctx, "fake-host")
	w.MarkRunExited(ctx, "fake-run", "fake-reason")
	w.SweepStuckTurns(ctx, "fake-host")
	w.WatchPane(ctx, "fake-host", "fake-session", "fake-pane")
	w.UnwatchPane(ctx, "fake-host", "fake-session", "fake-pane")
	w.ScheduleCodexNoticeCapture("fake-bot", "fake-run")
	w.SpawnAdoptedCapture("fake-run", "fake-bot")
	w.SpawnDetectGithubHost("fake-host")
	w.ScheduleRetentionAfterDelete()
	w.PurgeBotDir(ctx, "fake-bot", "fake-host")
	turns.EmitTurn(ctx, "fake-turn")
	check := func(name string, err error) {
		t.Helper()
		if err != nil && (strings.Contains(err.Error(), "not wired") || strings.Contains(err.Error(), "not_wired")) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := w.HerdrMaintenanceActive(ctx)
	check("maintenance", err)
	_, err = w.StartBot(ctx, "fake-bot")
	check("start", err)
	_, err = w.StartBotLocked(ctx, heldBot{id: "fake-bot"}, "fake-bot")
	check("start locked", err)
	check("restart", w.ResumeRestartLocked(ctx, "fake-bot", ports.StartOpts{}, nil))
	check("rotation", w.ResumeCredentialRotationLocked(ctx, "fake-bot", ports.StartOpts{}, "fake-run"))
	check("message", w.InsertSystemMessage(ctx, "fake-conversation", "fake"))
	check("stop for delete", w.StopForDeleteLocked(ctx, "fake-bot"))
	_, err = (lateAgyModels{c}).AgyModelsOnPane(ctx, "fake-host", "/fake/agy", nil)
	check("agy models", err)
	_, err = w.stopper()
	check("stopper", err)
	check("rearm retries", turns.RearmQueueRetries(ctx))
	check("rearm restamps", turns.RearmQueuedPromptRestamps(ctx))
	check("owed deliveries", turns.SettleOwedDeliveries(ctx, "fake-bot"))
	if got := capture.unwired(); len(got) != 0 {
		t.Fatalf("unwired hooks: %v", got)
	}
	if out.count.Load() != 0 || c.deny.Calls() != 0 {
		t.Fatalf("effects %d deny %d", out.count.Load(), c.deny.Calls())
	}
}

func TestLiveLifecycleAndRelayHooksReachTheirWiredServices(t *testing.T) {
	capture := &liveHookLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(previous) })
	c, out := liveHooksCore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	check := func(name string, err error) {
		t.Helper()
		if err != nil && (strings.Contains(err.Error(), "not wired") || strings.Contains(err.Error(), "not_wired") || strings.Contains(err.Error(), "尚未接")) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if problems := c.lcTurn.inputProblems(); len(problems) != 0 {
		t.Fatalf("turn inputs: %v", problems)
	}
	if gaps := c.lcObs.hooks.resolve().missing; len(gaps) != 0 {
		t.Errorf("observe gaps: %v", gaps)
	}
	if _, err := c.lcObs.hooks.runtime(); err != nil {
		t.Fatalf("observe inputs: %v", err)
	}
	if _, ok := c.events.reconnect.service(); !ok {
		t.Fatal("recovery service is not wired")
	}
	_, err := c.guardPending(ctx)
	check("host guard", err)
	s := turnSlots{c}
	_, err = s.StartBot(ctx, "fake-bot")
	check("start", err)
	_, err = s.StopBot(ctx, "fake-bot")
	check("stop", err)
	check("interrupt", s.InterruptTurn(ctx, "fake-bot", nil))
	_, err = s.Prompt(ctx, "fake-bot", "fake", "fake")
	check("prompt", err)
	_, err = s.PromptExpectRun(ctx, "fake-bot", "fake", "fake", "fake-run")
	check("prompt expected run", err)
	_, err = s.PromptFromAPIQueueIfBusy(ctx, "fake-bot", "fake", "fake", nil, prompt.RelaySrc{}, false, nil)
	check("relay prompt", err)
	_, err = s.Compact(ctx, "fake-bot", nil)
	check("compact", err)
	_, err = s.PromptExpectRunLocked(ctx, heldBot{id: "fake-bot"}, "fake-bot", "fake", "fake", "fake-run")
	check("locked prompt", err)
	_, err = s.CompactLocked(ctx, heldBot{id: "fake-bot"}, "fake-bot", nil)
	check("locked compact", err)
	fence := ports.HostFence{HostID: "fake-host", Generation: 1}
	_, err = s.Fence(ctx, "fake-host")
	check("fence", err)
	_, err = s.RunIfCurrent(ctx, fence, func(context.Context) error { t.Error("stale fake host accepted"); return nil })
	check("host gate", err)
	s.HostChanged(ctx, fence)
	s.OnTurnAuthFailure(ctx, db.Bot{ID: "fake-bot", Kind: "fake"}, fence)
	check("limit clearer", s.ClearLimitHitForBot(ctx, db.Bot{ID: "fake-bot", Kind: "fake"}))
	s.ArmStall(ctx, "fake-run", "fake-bot", "fake-turn")
	s.ArmProgress(ctx, "fake-run", "fake-bot", "fake-turn")
	p := pollTurnClose{c}
	_, err = p.TurnCloseFence(ctx, "fake-bot")
	check("turn close fence", err)
	check("turn close auth", p.TurnCloseAuthFailure(ctx, "fake-bot", &fence))
	check("turn close ok", p.TurnCloseOK(ctx, "fake-bot", &fence))
	check("turn close limit", p.TurnCloseClearLimit(ctx, "fake-bot"))
	check("poll status", (pollStatus{c}).BotStatusChanged(ctx, "fake-bot"))
	(pollMessageHooks{c}).ChildDoneAfterCompletedTurn("fake-turn")
	c.sweepChildDone(ctx)
	unlock, err := (liveIO{c}).LockBot(ctx, "fake-bot")
	check("bot lock", err)
	if unlock != nil {
		unlock()
	}
	_, err = (bgStuckPrompt{c}).PromptFromAPIQueueIfBusy(ctx, "fake-bot", "fake", "fake", nil, prompt.RelaySrc{}, false, nil)
	check("background prompt", err)
	c.events.reconnect.Recover(ctx, "local", "fake-session")
	c.run.probes.flushQueued("fake-bot")
	c.lcRun.peers.RecordDelivery(ctx, "fake-bot", "fake-turn", stop.DeliveryRecord{}, "fake-time")
	c.lcRun.peers.MarkRunExited(ctx, "fake-run", "fake-reason")
	c.stopPreview(ctx, "fake-bot", nil)
	(apiDeleteCleanup{c: c, w: &reconcileWorld{c: c}}).SweepSchedules(nil)
	(obsReconcile{c}).ScheduleDeferredPass("fake-host")
	(obsNotices{c}).ScheduleCodexNoticeCapture("fake-bot", "fake-run")
	c.observeSessionPause(ctx, db.Run{BotID: "fake-bot"})
	(obsIdentities{c.lcObs.peers}).ForHost(ctx, "fake-host", "fake-identity")
	(obsRemoteHomes{c.lcObs.peers}).CachedHome(ctx, "fake-host")
	_, _, err = (turnErrHost{c: c, marks: c.lcErr.marks}).ReadRunPaneRecentUnwrapped(ctx, db.Run{BotID: "fake-bot"}, "fake-pane", 1)
	check("error capture", err)
	_, err = c.lcErr.hits.deps()
	check("quota hit dependencies", err)
	_, err = (lateQuota{rt: &c.rt}).access()
	check("quota access", err)
	_, err = (lateLimits{store: c.store, run: &c.run}).deps()
	check("limit clearing dependencies", err)
	_, err = c.lcSend.peers.RelayQueueDenial(ctx, "fake-turn")
	check("relay queue denial", err)
	_, err = (promptMessages{c}).Insert(ctx, messages.NewMessage{ConversationID: "fake-conversation", Content: "fake"})
	check("prompt messages", err)
	r := rtSlots{c}
	_, err = r.ReadRunPane(ctx, "fake-bot", nil, "fake-pane", ports.PaneReadVisible, 1)
	check("run pane", err)
	_, err = r.ReadStyledRunPane(ctx, "fake-bot", nil, "fake-pane", ports.PaneReadVisible, 1)
	check("styled pane", err)
	check("system message", r.AppendSystemMessage(ctx, "fake-bot", "fake"))
	check("idempotent system message", r.AppendSystemMessageIdempotent(ctx, "fake-bot", "fake", nil))
	check("publish turn", r.Publish(ctx, ports.TurnEvent{}))
	check("turn changed", r.TurnChanged(ctx, "fake-turn"))
	_, err = r.Emit(ctx, ports.EventEnvelope{})
	check("emit event", err)
	check("status event", r.BotStatusChanged(ctx, "fake-bot"))
	if got := capture.unwired(); len(got) != 0 {
		t.Fatalf("unwired hooks: %v", got)
	}
	if out.count.Load() != 0 || c.deny.Calls() != 0 {
		t.Fatalf("effects %d deny %d", out.count.Load(), c.deny.Calls())
	}
}

func TestLiveShareHooksReachTheirWiredServices(t *testing.T) {
	capture := &liveHookLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(previous) })
	c, out := liveHooksCore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	check := func(name string, err error) {
		t.Helper()
		if errors.Is(err, admin.ErrNotWired) {
			t.Errorf("%s: %v", name, err)
		}
	}
	a := shareAuthority{c}
	fence := ports.HostFence{HostID: "fake-host", Generation: 1}
	_, err := a.Fence(ctx, "fake-host")
	check("fence", err)
	_, err = a.IsCurrent(ctx, fence)
	check("authority", err)
	_, err = a.Home(ctx, fence)
	check("home", err)
	_, err = a.RunIfCurrent(ctx, fence, func(context.Context) error { t.Error("stale fake host accepted"); return nil })
	check("host gate", err)
	_, err = (shareConfig{c}).ShareBaseURL(ctx)
	check("base URL", err)
	_, err = (shareConfig{c}).FoldersRoot(ctx)
	check("folders root", err)
	_, err = (shareBotLinks{c}).BotConnected(ctx, "fake-bot")
	check("bot links", err)
	_, err = (shareModels{c}).List(ctx, "fake-host", "fake", nil, false)
	check("models", err)
	_, err = (sharePrompts{c}).PromptShare(ctx, "fake-bot", "fake", "fake", "fake")
	check("prompt", err)
	check("reminder", (shareSVG{c: c}).RemindBot(ctx, "fake-bot", "fake", "fake"))
	ps := previewSessions{c}
	_, err = ps.CurrentFence(ctx, "fake-host")
	check("preview fence", err)
	_, err = ps.SessionForBot(ctx, "fake-bot", "fake-host")
	check("preview bot session", err)
	_, err = ps.SessionForRun(ctx, "fake-run")
	check("preview run session", err)
	_, err = ps.IsConnected(ctx, fence, "fake-session")
	check("preview connection", err)
	_, _, err = (previewTunnels{c: c}).Open(ctx, "fake-host", 12345)
	check("preview tunnel", err)
	directDir := filepath.Join(c.dataRoot(), "bots", "fake-direct")
	if err := os.MkdirAll(directDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directDir, 0755); err != nil {
		t.Fatal(err)
	}
	c.share.prepare.Local.MarkShareKeep("fakekeep")
	keep := filepath.Join(c.dataRoot(), "outbox", "fakekeep", outbox.ShareKeepMark)
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("share keep: %v", err)
	}
	c.share.prepare.Local.UnmarkShareKeep("fakekeep")
	if _, err := os.Stat(keep); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("share unkeep: %v", err)
	}
	root := filepath.Join(c.opts.dataDir, "share-fixture")
	made := filepath.Join(root, "fake-folder")
	if err := os.Mkdir(made, 0700); err != nil {
		t.Fatal(err)
	}
	c.shareFolderMade(made)
	if err := c.removeMadeShareFolder(made); err != nil {
		t.Fatalf("share rollback: %v", err)
	}
	if _, err := os.Stat(made); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("share folder remains: %v", err)
	}
	installed, err := c.share.prepare.Local.InstallPrompt("fake-direct", []byte("fake prompt"))
	if err != nil {
		t.Fatalf("direct local share prompt: %v", err)
	}
	if want := filepath.Join(c.dataRoot(), "bots", "fake-direct", admin.PromptFile); installed != want {
		t.Fatalf("prompt path %q, want %q", installed, want)
	}
	content, err := os.ReadFile(installed)
	if err != nil || string(content) != "fake prompt" {
		t.Fatalf("prompt contents %q, %v", content, err)
	}
	dirInfo, err := os.Stat(directDir)
	if err != nil || dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("prompt directory mode: %v %v", dirInfo, err)
	}
	st, err := os.Stat(installed)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("prompt mode: %v %v", st, err)
	}
	if _, err := c.share.prepare.Local.InstallPrompt("../fake-escape", []byte("fake")); err == nil {
		t.Fatal("invalid bot ID was accepted")
	}
	launcher, ok := c.lcRun.run.StartLauncher(c.lcRun.launcher).(start.ServiceLauncher)
	if !ok {
		t.Fatal("start launcher is not wired")
	}
	path, err := launcher.Deps.InstallRestrictedPrompt(context.Background(), db.Bot{ID: "fake-bot", Kind: "claude"}, "local", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("local share prompt: %v", err)
	}
	if want := filepath.Join(c.dataRoot(), "bots", "fake-bot", admin.PromptFile); path != want {
		t.Fatalf("prompt path %q, want %q", path, want)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("prompt mode: %v %v", info, err)
	}
	if gap := c.shareRemoteMissing(); gap != "" {
		t.Fatalf("share remote: %s", gap)
	}
	if got := capture.unwired(); len(got) != 0 {
		t.Fatalf("unwired hooks: %v", got)
	}
	if out.count.Load() != 0 || c.deny.Calls() != 0 {
		t.Fatalf("effects %d deny %d", out.count.Load(), c.deny.Calls())
	}
}

func TestShadowHostHooksDoNotReachExternalPorts(t *testing.T) {
	c := shadowCore(t, nil)
	c.state.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := hostConnHooks{p: c.hosts.conns.peers, c: c}
	fence := ports.HostFence{HostID: "fake-host", Generation: 1}
	h.HostChanged(ctx, fence)
	h.BaselineDetected(ctx, "fake-host", fence, "fake-time")
	h.ForgetHostObservations(ctx, "fake-host")
	h.HostRemoved(ctx, "fake-host")
	_ = h.Reconcile(ctx, "fake-host")
	h.RearmRelay(ctx, "fake-host")
	h.BeforeDetect(ctx, "fake-host")
	h.BeforeTighten(ctx, "fake-host")
	h.AfterTighten(ctx, "fake-host")
	h.Autostart(ctx, "fake-host", false)
	path, err := c.share.prepare.Local.InstallPrompt("fake-shadow", []byte("fake"))
	if err != nil {
		t.Fatalf("shadow prompt: %v", err)
	}
	if want := filepath.Join(c.dataRoot(), "bots", "fake-shadow", admin.PromptFile); path != want {
		t.Fatalf("shadow prompt path %q", path)
	}
	if _, err := c.share.prepare.Local.InstallPrompt("../fake-escape", []byte("fake")); err == nil {
		t.Fatal("invalid bot ID accepted")
	}
	if got := c.deny.Calls(); got != 0 {
		t.Fatalf("shadow hooks attempted %d external operations", got)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(c.dataRoot(), "bots", "fake-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.share.prepare.Local.InstallPrompt("fake-link", []byte("fake")); err == nil {
		t.Fatal("shadow symlink escape accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, admin.PromptFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outside prompt: %v", err)
	}
	if got := c.deny.Calls(); got != 1 {
		t.Fatalf("symlink refusal count = %d, want 1", got)
	}
}
