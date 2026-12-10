package runwire

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/spoolreplay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func noNil(t *testing.T, name string, v any) {
	t.Helper()
	rv := reflect.ValueOf(v)
	for i := range rv.NumField() {
		f := rv.Field(i)
		k := f.Kind()
		nilable := k == reflect.Interface || k == reflect.Pointer || k == reflect.Func || k == reflect.Map || k == reflect.Slice || k == reflect.Chan
		if nilable && f.IsNil() {
			t.Errorf("%s.%s 是 nil", name, rv.Type().Field(i).Name)
		}
	}
}

func build(t *testing.T, e *env) *Run {
	t.Helper()
	r, err := Build(e.ctx, e.b, Options{ReadDB: e.ro})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBuildLeavesNoDependencyNil(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	path := "/usr/bin"
	r.Setup.DaemonPATH = &path
	noNil(t, "Run", *r)
	noNil(t, "setup.Deps", r.Setup)
	noNil(t, "messages.Deps", e.b.MessagesDeps())
	noNil(t, "stuckturns.Deps", e.b.StuckDeps())
	noNil(t, "spoolreplay.Deps", e.b.SpoolDeps(LateHookProcessor{B: e.b}, func() {}))
	noNil(t, "lcaux.AlertDeps", r.Alerts)
	noNil(t, "lcaux.ServicesDeps", r.Services)
	noNil(t, "lcaux.DefaultSessionDeps", r.DefaultSession)
	screens, ok := e.b.PollerDeps(nil, nil, nil).Screen.(poller.Screens)
	if !ok || screens.Parser == nil || screens.Parser != e.b.RT.CaptureParser {
		t.Error("poller 的 claude LiveActivity 沒有拿到 RuntimeSet 的 CaptureParser")
	}
}

func TestBuildRefusesAnIncompleteBase(t *testing.T) {
	e := newEnv(t)
	if _, err := Build(e.ctx, e.b, Options{}); err == nil {
		t.Error("沒有 ReadDB 也建得起來")
	}
	e.b.Auth = nil
	if _, err := Build(e.ctx, e.b, Options{ReadDB: e.ro}); err == nil {
		t.Error("Base 缺欄位也建得起來")
	}
}

func TestLoopsAndRecoverySteps(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	var names []string
	for _, l := range r.Loops() {
		names = append(names, l.Name)
		if l.Run == nil {
			t.Errorf("迴圈 %s 沒有 Run", l.Name)
		}
	}
	want := []string{LoopStuckTurns, LoopHookSpool, LoopBotTrashGC, LoopLateProof, LoopAgyImages, LoopAttach, LoopSurvey}
	if !slices.Equal(names, want) {
		t.Errorf("loops = %v", names)
	}
	steps := r.Recover()
	if len(steps) != 2 || steps[0].Order != 40 || steps[1].Order != 140 {
		t.Errorf("steps = %+v", steps)
	}
}

func TestLoopsStopWhenTheContextEnds(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, l := range r.Loops() {
			if l.Name == LoopStuckTurns {
				continue
			}
			l.Run(ctx)
		}
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("迴圈在 ctx 結束後沒有返回")
	}
}

func TestJudgeSettleStepClosesPendingRows(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	if _, err := e.raw.Exec(`INSERT INTO judge_shadow (id, at, bot_id, run_id, kind, matched_line, composer_idle, regex_verdict, error)
		VALUES ('j1','t','b','r','claude','x',0,'limit_hit','pending'), ('j2','t','b','r','claude','x',0,'limit_hit',NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := r.Recover()[0].Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.scalar("SELECT error FROM judge_shadow WHERE id='j1'"); got != "interrupted" {
		t.Errorf("j1 error = %q", got)
	}
	if got := e.scalar("SELECT error FROM judge_shadow WHERE id='j2'"); got != "" {
		t.Errorf("j2 error = %q", got)
	}
}

func TestSystemMessagesLandInTheShadowDB(t *testing.T) {
	e := newEnv(t)
	build(t, e)
	w := SystemMessages{B: e.b, Mode: ports.ModeReplay}
	if err := w.AppendSystemMessage(e.ctx, "b", "hello"); err != nil {
		t.Fatal(err)
	}
	key := "k1"
	for range 2 {
		if err := w.AppendSystemMessageIdempotent(e.ctx, "b", "once", &key); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.scalar("SELECT count(*) FROM messages WHERE conversation_id='c' AND role='system' AND content='hello'"); got != "1" {
		t.Errorf("hello rows = %s", got)
	}
	if got := e.scalar("SELECT count(*) FROM messages WHERE conversation_id='c' AND content='once'"); got != "1" {
		t.Errorf("idempotent rows = %s", got)
	}
}

type limitExec struct {
	*portstest.FakeHostExecPort
	limit int64
	ok    bool
}

func (x *limitExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	x.limit, x.ok = ports.ExecOutputLimit(ctx)
	return x.FakeHostExecPort.Exec(ctx, fence, cmd, stdin)
}

func TestSpoolRootIsRemoteRootForAndOutputLimitIs256MiB(t *testing.T) {
	e := newEnv(t)
	x := &limitExec{FakeHostExecPort: e.host.HostExec}
	e.b.RT.HostExec = x
	d := e.b.SpoolDeps(LateHookProcessor{B: e.b}, func() {})
	if _, err := d.Exec.Exec(e.ctx, e.localFence(), "true", nil); err != nil {
		t.Fatal(err)
	}
	if !x.ok || x.limit < 256<<20 {
		t.Errorf("MaxOutput = %d (set=%v)，要 ≥256 MiB", x.limit, x.ok)
	}
	if d.Instance != e.b.Instance || e.b.RemoteRoot() != hosts.RemoteRootFor("shadow", true) {
		t.Errorf("spool root 不是 RemoteRootFor：instance=%q root=%q", d.Instance, e.b.RemoteRoot())
	}
	if (&Base{}).RemoteRoot() != hosts.RemoteRootFor("", false) {
		t.Error("沒有 instance 時 root 不是預設的 RemoteRootFor")
	}
	if strings.Contains(e.b.RemoteRoot(), e.b.DataDir) {
		t.Error("spool root 帶進了本機 data dir")
	}
}

func TestSpoolHostsOnlyListsConnectedRemotes(t *testing.T) {
	e := newEnv(t)
	h := SpoolHosts{B: e.b}
	if got := h.ConnectedRemotes(e.ctx); len(got) != 0 {
		t.Errorf("remotes = %v", got)
	}
	if f, ok := h.Fence(e.ctx, LocalHost); !ok || f != e.localFence() {
		t.Errorf("fence = %v %v", f, ok)
	}
	if _, ok := h.Fence(e.ctx, "nope"); ok {
		t.Error("不存在的主機拿到 fence")
	}
}

type wrongPane struct {
	*portstest.FakeHerdrPort
	pane, source string
}

func (w wrongPane) PaneReadANSI(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	r, err := w.FakeHerdrPort.PaneReadANSI(ctx, fence, session, paneID, source, lines)
	r.PaneID, r.Source = w.pane, w.source
	return r, err
}

func TestRelayScreensForReads80StyledVisibleLinesAndRejectsAnotherPane(t *testing.T) {
	e := newEnv(t)
	hooks := LiveRelayHooks{B: e.b}
	screens, pane, ok := hooks.ScreensFor(e.ctx, e.run())
	if !ok || pane != "p1" {
		t.Fatalf("ScreensFor = %v %q", ok, pane)
	}
	if _, err := screens.ReadStyled(e.ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	calls := e.host.Herdr.CallsSnapshot()
	last := calls[len(calls)-1]
	if last.Method != "pane.read_ansi" || last.Lines != 80 || last.Source != ports.PaneReadVisible || last.Session != "s" || last.Fence != e.localFence() {
		t.Errorf("read = %+v", last)
	}
	for _, bad := range []wrongPane{{pane: "p2"}, {pane: "p1", source: "recent"}} {
		bad.FakeHerdrPort = e.host.Herdr
		e.b.RT.HerdrPort = bad
		if _, err := screens.ReadStyled(e.ctx, "p1"); err == nil {
			t.Errorf("pane=%q source=%q 的快照沒有被拒絕", bad.pane, bad.source)
		}
	}
}

func TestScreensForRefusesHandedOffAndDisconnectedRuns(t *testing.T) {
	e := newEnv(t)
	hooks := LiveRelayHooks{B: e.b}
	run := e.run()
	run.BotID = "gone"
	if _, _, ok := hooks.ScreensFor(e.ctx, run); ok {
		t.Error("已移交的 bot 還拿得到畫面")
	}
	e.host.HostRuntime.SetConnected(e.localFence(), "s", false)
	if _, _, ok := hooks.ScreensFor(e.ctx, e.run()); ok {
		t.Error("session 沒連上還拿得到畫面")
	}
}

func TestRefuseHandedOffNamesTheOwner(t *testing.T) {
	e := newEnv(t)
	rt := StopRuntime{B: e.b}
	if err := rt.RefuseHandedOff(e.ctx, "b"); err != nil {
		t.Errorf("自己管的 bot 被拒：%v", err)
	}
	err := rt.RefuseHandedOff(e.ctx, "gone")
	if err == nil || !strings.Contains(err.Error(), "m4p") {
		t.Errorf("err = %v", err)
	}
	if to, err := (StopTrash{B: e.b}).HandedOffTo(e.ctx, "gone"); err != nil || to == nil || *to != "m4p" {
		t.Errorf("HandedOffTo = %v %v", to, err)
	}
}

func TestRestartInProgressReadsTheSameHoldsStartTakes(t *testing.T) {
	e := newEnv(t)
	rt := StopRuntime{B: e.b}
	if rt.RestartInProgress("b") {
		t.Fatal("還沒開始就 in progress")
	}
	release := StartHolds{B: e.b}.BeginHold("b")
	if !rt.RestartInProgress("b") || rt.RestartInProgress("gone") {
		t.Error("stop 看不到 start 拿的 hold")
	}
	release()
	if rt.RestartInProgress("b") {
		t.Error("放掉後還 in progress")
	}
}

func TestStartHostsRefuseAStaleGeneration(t *testing.T) {
	e := newEnv(t)
	h := StartHosts{B: e.b}
	e.b.Auth.Apply([]hosts.HostCfg{{Name: "m4p", SSH: "m4p", HerdrSession: "rs"}})
	old, err := h.Fence(e.ctx, "m4p")
	if err != nil || old == nil {
		t.Fatalf("fence = %v %v", old, err)
	}
	e.host.HostExec.SetExecResult("echo hi", ports.ExecResult{Stdout: "hi\n"})
	if out, current, err := h.ExecIfCurrent(e.ctx, *old, "echo hi"); err != nil || !current || out != "hi\n" {
		t.Fatalf("current exec = %q %v %v", out, current, err)
	}
	if session, ok := e.b.SessionForHost("m4p"); !ok || session != "rs" {
		t.Errorf("remote session = %q %v", session, ok)
	}
	if _, ok := e.b.Auth.Reconnect("m4p"); !ok {
		t.Fatal("reconnect failed")
	}
	before := len(e.host.Log.Snapshot())
	ran := false
	current, err := h.RunIfCurrent(e.ctx, *old, func() error { ran = true; return nil })
	if current || ran || err != nil {
		t.Errorf("RunIfCurrent(stale) = %v ran=%v err=%v", current, ran, err)
	}
	if _, current, _ := h.ExecIfCurrent(e.ctx, *old, "echo hi"); current {
		t.Error("換代後舊 fence 還能執行")
	}
	if len(e.host.Log.Snapshot()) != before {
		t.Error("舊 fence 的指令還是送到了 HostExec")
	}
	if ok, _ := h.IsCurrent(e.ctx, *old); ok {
		t.Error("舊 fence 還算 current")
	}
	if host, ok := (SetupHosts{B: e.b}).Lookup(e.ctx, "m4p"); !ok || host.Fence == *old {
		t.Errorf("setup 沒拿到新一代：%+v", host)
	}
	if _, ok := (SpoolHosts{B: e.b}).Fence(e.ctx, "m4p"); ok {
		t.Error("沒連上的遠端拿到 spool fence")
	}
	fresh, _ := h.Fence(e.ctx, "m4p")
	e.host.HostRuntime.SetConnected(*fresh, "rs", true)
	if f, ok := (SpoolHosts{B: e.b}).Fence(e.ctx, "m4p"); !ok || f.Generation != fresh.Generation || f.Generation == old.Generation {
		t.Errorf("spool 沒拿到新一代：%+v", f)
	}
	if got := (SpoolHosts{B: e.b}).ConnectedRemotes(e.ctx); !slices.Equal(got, []string{"m4p"}) {
		t.Errorf("connected remotes = %v", got)
	}
}

func TestStartIntentsWriteTheShadowDB(t *testing.T) {
	e := newEnv(t)
	in := StartIntents{B: e.b}
	id, err := in.PrepareIntent(e.ctx, "b", LocalHost, map[string]any{"why": "test"}, 60)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.scalar("SELECT subject_id || '/' || kind FROM intents WHERE id=?", id); got != "b/restart" {
		t.Errorf("intent = %q", got)
	}
	if err := in.CompleteIntent(e.ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := e.scalar("SELECT status FROM intents WHERE id=?", id); got != "done" {
		t.Errorf("status = %q", got)
	}
}

func TestInboxAdaptersWriteSupervisorNotes(t *testing.T) {
	e := newEnv(t)
	bot := "b"
	if err := (InboxPusher{B: e.b}).PushInbox(e.ctx, "k1", "child_alert", nil, &bot, nil, map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	inserted, err := SetupInbox{B: e.b}.PushOpsAlert(e.ctx, "ops1", "b", map[string]any{"a": 1})
	if err != nil || !inserted {
		t.Fatalf("ops alert = %v %v", inserted, err)
	}
	if again, _ := (SetupInbox{B: e.b}).PushOpsAlert(e.ctx, "ops1", "b", map[string]any{"a": 1}); again {
		t.Error("同一把 key 插了兩次")
	}
	if got := e.scalar("SELECT count(*) FROM supervisor_inbox"); got != "2" {
		t.Errorf("inbox rows = %s", got)
	}
}

func TestTurnEchoTextsReadsPromptAndUserMessages(t *testing.T) {
	e := newEnv(t)
	if _, err := e.raw.Exec(`INSERT INTO turns (id, conversation_id, run_id, origin, status, prompt_text, created_at) VALUES ('t1','c','r','web','in_flight','delivered text','t');
		INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m1','c','t1','user','typed text','web','t1'), ('m2','c','t1','assistant','reply','hook','t2');`); err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func(context.Context, ports.TurnID) ([]string, error){
		"poller": PollerState{B: e.b}.EchoTexts, "stuck": StuckHost{B: e.b}.TurnEchoTexts, "stop": StopTurns{B: e.b}.TurnEchoTexts,
	} {
		got, err := read(e.ctx, "t1")
		if err != nil || len(got) < 2 || got[0] != "delivered text" || !slices.Contains(got, "typed text") || slices.Contains(got, "reply") {
			t.Errorf("%s echo texts = %v %v", name, got, err)
		}
	}
}

func TestEchoSQLMatchesRustVerbatim(t *testing.T) {
	for path, sql := range map[string]string{
		"../../../../crates/am-lifecycle/src/lifecycle/poller.rs": sqlTurnPromptText,
		"../../../../crates/am-base/src/db.rs":                    sqlTurnUserMessages,
	} {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), `"`+sql+`"`) {
			t.Errorf("%s 裡找不到逐字的 %q", path, sql)
		}
	}
}

func TestRefuseHandedOffTextMatchesRust(t *testing.T) {
	e := newEnv(t)
	src, err := os.ReadFile("../../../../crates/am-lifecycle/src/handoff.rs")
	if err != nil {
		t.Fatal(err)
	}
	var lc *ports.LcError
	if !errors.As(StopRuntime{B: e.b}.RefuseHandedOff(e.ctx, "gone"), &lc) {
		t.Fatal("不是 LcError")
	}
	msg, _ := lc.Body["message"].(string)
	if msg == "" || !strings.Contains(string(src), `"`+strings.Replace(msg, "m4p", "{host}", 1)+`"`) {
		t.Errorf("拒絕訊息 %q 不是 Rust 原文", msg)
	}
}

type fakeAPIBots struct{ calls []string }

func (f *fakeAPIBots) RecoveryReady() bool { return true }
func (f *fakeAPIBots) BeginStop(context.Context, stop.APIRunKey, stop.APIBeginStopMode) (stop.APIBeginStopResult, error) {
	f.calls = append(f.calls, "begin")
	return stop.APIBeginStopResult{}, nil
}
func (f *fakeAPIBots) StopProof(_ context.Context, k stop.APIRunKey) (stop.APIRunKey, error) {
	return k, nil
}
func (f *fakeAPIBots) CancelAndJoin(context.Context, stop.APITurnKey) error { return nil }
func (f *fakeAPIBots) InterruptTurn(context.Context, stop.APITurnKey) (bool, error) {
	return true, nil
}
func (f *fakeAPIBots) RecoverUnknown(context.Context, ports.RunID) error { return nil }

type fakeProcessor struct{ n int }

func (p *fakeProcessor) ProcessLocked(context.Context, ports.BotLockGuard, hookrecv.HookBody) error {
	p.n++
	return nil
}

func TestUnwiredPeersFailClosedAndWiredPeersForward(t *testing.T) {
	e := newEnv(t)
	api := LateAPIBots{B: e.b}
	if api.RecoveryReady() {
		t.Error("沒接線的 API bot 回報 recovery ready")
	}
	if _, err := api.BeginStop(e.ctx, stop.APIRunKey{}, stop.APIBeginStopMode{}); !errors.Is(err, ErrNotWired) {
		t.Errorf("BeginStop err = %v", err)
	}
	if _, err := api.InterruptTurn(e.ctx, stop.APITurnKey{}); !errors.Is(err, ErrNotWired) {
		t.Errorf("InterruptTurn err = %v", err)
	}
	proc := LateHookProcessor{B: e.b}
	if err := proc.ProcessLocked(e.ctx, nil, hookrecv.HookBody{}); !errors.Is(err, ErrNotWired) {
		t.Errorf("ProcessLocked err = %v", err)
	}
	if _, err := (LateQueue{B: e.b}).RevokeQueuedTurn(e.ctx, "t", "why"); !errors.Is(err, ErrNotWired) {
		t.Errorf("RevokeQueuedTurn err = %v", err)
	}
	if _, err := (SetupCodexHooks{B: e.b}).InstallLocal(e.ctx, "/x"); !errors.Is(err, ErrNotPorted) {
		t.Errorf("codex InstallLocal err = %v", err)
	}
	if err := (SetupCLIHooks{B: e.b}).InstallLocalAgy(e.ctx); !errors.Is(err, ErrNotPorted) {
		t.Errorf("agy install err = %v", err)
	}
	if s := (SetupRemoteGuard{B: e.b}).Script(); !strings.Contains(s, "exit 2") || strings.Contains(s, "exit 0") {
		t.Errorf("沒移植的 kill guard 不是 fail-closed：%q", s)
	}
	if _, ok := (StartRoutes{B: e.b}).Herdr(e.ctx, LocalHost, "s", nil); ok {
		t.Error("沒接線卻拿到 herdr client")
	}
	if (StopRuntime{B: e.b}).StopPreview(e.ctx, "b", nil) {
		t.Error("沒接線的 StopPreview 回成功")
	}

	fa, fp := &fakeAPIBots{}, &fakeProcessor{}
	e.b.Peers.StopAPIBots = func() stop.APIBots { return fa }
	e.b.Peers.HookProcessor = func() spoolreplay.Processor { return fp }
	if !api.RecoveryReady() {
		t.Error("接線後 RecoveryReady 沒轉送")
	}
	if _, err := api.BeginStop(e.ctx, stop.APIRunKey{}, stop.APIBeginStopMode{}); err != nil || len(fa.calls) != 1 {
		t.Errorf("BeginStop 沒轉送：%v %v", err, fa.calls)
	}
	if err := proc.ProcessLocked(e.ctx, nil, hookrecv.HookBody{}); err != nil || fp.n != 1 {
		t.Errorf("ProcessLocked 沒轉送：%v %d", err, fp.n)
	}
}

func TestStuckHousekeepingForwardsToPeers(t *testing.T) {
	e := newEnv(t)
	h := StuckHousekeeping{B: e.b}
	h.SweepDeadPanes(e.ctx)
	h.RetainRuns(e.ctx, []ports.RunID{"r"})
	var got []string
	e.b.Peers.SweepDeadPanes = func(context.Context) { got = append(got, "dead") }
	e.b.Peers.RetainRuns = func(_ context.Context, ids []ports.RunID) { got = append(got, "retain:"+strings.Join(ids, ",")) }
	e.b.Peers.SweepChildAlerts = func(context.Context) { got = append(got, "alerts") }
	e.b.Peers.SweepChildDone = func(context.Context) { got = append(got, "done") }
	h.SweepDeadPanes(e.ctx)
	h.RetainRuns(e.ctx, []ports.RunID{"r"})
	h.SweepChildAlerts(e.ctx)
	h.SweepChildDone(e.ctx)
	if want := []string{"dead", "retain:r", "alerts", "done"}; !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestEventsReachTheSink(t *testing.T) {
	e := newEnv(t)
	bot := "b"
	StartEvents{B: e.b}.Emit(e.ctx, "bot_changed", &bot, map[string]any{"z": 1, "a": 2})
	JudgeDeps{B: e.b}.Emit(e.ctx, "judge_shadow", map[string]any{"id": "j"})
	LiveEmitter{B: e.b}.BotStatus(e.ctx, "b")
	evs := e.host.EventSink.EventsSnapshot()
	if len(evs) < 2 || evs[0].Kind != "bot_changed" || evs[0].PayloadJSON != `{"a":2,"z":1}` || evs[1].Kind != "judge_shadow" {
		t.Errorf("events = %+v", evs)
	}
	if got := e.host.EventSink.StatusChangesSnapshot(); !slices.Contains(got, "b") {
		t.Errorf("status changes = %v", got)
	}
}

func TestPaneGoneAsksHerdr(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	_ = r
	hooks := LiveRelayHooks{B: e.b}
	if !hooks.PaneGone(e.ctx, e.run()) {
		t.Error("herdr 沒有這個 pane 卻判定還在")
	}
	agent := "claude"
	e.host.Herdr.SetPane(ports.HerdrPaneInfo{ID: "p1", WorkspaceID: "ws", TabID: "tab", Agent: &agent})
	e.host.Herdr.SetAgent(ports.HerdrAgentInfo{Name: "proj-alfa", PaneID: "p1"})
	if hooks.PaneGone(e.ctx, e.run()) {
		t.Error("pane 還在卻判定沒了")
	}
	run := e.run()
	run.PaneID = nil
	if hooks.PaneGone(e.ctx, run) {
		t.Error("沒有 pane 的 run 判定 pane 沒了")
	}
}

func TestStopTrashAttachmentsDirIsUnderTheDataDir(t *testing.T) {
	e := newEnv(t)
	if got := (StopTrash{B: e.b}).AttachmentsDir("b"); got != e.b.DataDir+"/attachments/b" {
		t.Errorf("dir = %q", got)
	}
	if _, _, err := (StopTrash{B: e.b}).MoveIn(e.ctx, "b", stop.TrashKind("workspace"), "/x"); err == nil {
		t.Error("沒移植的回收區回成功")
	}
}
