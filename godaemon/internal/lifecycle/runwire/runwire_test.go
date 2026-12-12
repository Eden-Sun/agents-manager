package runwire

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/bottrash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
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
	r, err := Build(e.b, Options{ReadDB: e.ro})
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
	noNil(t, "lcaux.AlertDeps", r.Alerts)
	noNil(t, "lcaux.ServicesDeps", r.Services)
	noNil(t, "lcaux.DefaultSessionDeps", r.DefaultSession)
}

func TestBuildRefusesAnIncompleteBase(t *testing.T) {
	e := newEnv(t)
	if _, err := Build(e.b, Options{}); err == nil {
		t.Error("沒有 ReadDB 也建得起來")
	}
	e.b.Auth = nil
	if _, err := Build(e.b, Options{ReadDB: e.ro}); err == nil {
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
	want := []string{"bot-trash-gc", "agy-images-collect", "attach-sweep", "survey-watcher"}
	if !slices.Equal(names, want) {
		t.Errorf("loops = %v", names)
	}
	steps := r.Recover()
	if len(steps) != 4 || steps[0].Order != 140 || steps[1].Order != 150 || steps[1].Name != "shim_refresh_at_startup" || steps[2].Order != 160 || steps[2].Name != "grok_agy_hook_heal" || steps[3].Order != 170 || steps[3].Name != "attach_reconcile_orphans" {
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
	e.auth.Apply([]hosts.HostCfg{{Name: "m4p", SSH: "m4p", HerdrSession: "rs"}})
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
	if _, ok := e.auth.Reconnect("m4p"); !ok {
		t.Fatal("reconnect failed")
	}
	before := len(e.host.Log.Snapshot())
	ran := false
	current, err := h.RunIfCurrent(e.ctx, *old, func(context.Context) error { ran = true; return nil })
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
	got, err := StopTurns{B: e.b}.TurnEchoTexts(e.ctx, "t1")
	if err != nil || len(got) < 2 || got[0] != "delivered text" || !slices.Contains(got, "typed text") || slices.Contains(got, "reply") {
		t.Errorf("echo texts = %v %v", got, err)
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
	if _, err := (LateMessages{B: e.b}).Insert(e.ctx, messages.NewMessage{}); !errors.Is(err, ErrNotWired) {
		t.Errorf("Insert err = %v", err)
	}
	if !(&Run{Base: e.b}).MarkRunExited(e.ctx, "r", "x") {
		t.Error("沒接線的 MarkRunExited 回報已記錄")
	}
	if _, err := (LateQueue{B: e.b}).RevokeQueuedTurn(e.ctx, "t", "why"); !errors.Is(err, ErrNotWired) {
		t.Errorf("RevokeQueuedTurn err = %v", err)
	}
	if _, err := (SetupCodexHooks{B: e.b}).InstallRemote(e.ctx, ports.HostFence{}, "/x", "r"); err == nil {
		t.Errorf("codex InstallRemote err = %v", err)
	}
	if _, err := (SetupCLIHooks{B: e.b}).InstallRemoteAgy(e.ctx, ports.HostFence{}, nil); err == nil {
		t.Errorf("agy remote install err = %v", err)
	}
	if trusted, err := (SetupCodexHooks{B: e.b}).InstallLocal(e.ctx, filepath.Join(t.TempDir(), "codex")); err != nil || trusted {
		t.Errorf("codex InstallLocal = %v %v", trusted, err)
	}
	if _, err := os.Stat(filepath.Join(e.b.DataDir, "codex-hook.sh")); err != nil {
		t.Errorf("codex dispatcher 沒寫進資料目錄：%v", err)
	}
	if err := (SetupCLIHooks{B: e.b}).InstallLocalAgy(e.ctx); err == nil {
		t.Error("沒有家目錄卻裝了 agy hook")
	}
	e.b.Home = t.TempDir()
	if err := (SetupCLIHooks{B: e.b}).InstallLocalAgy(e.ctx); err != nil {
		t.Errorf("agy install err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.b.Home, ".gemini", "config", "hooks.json")); err != nil {
		t.Errorf("agy hooks.json 沒寫進家目錄：%v", err)
	}
	if err := e.b.HealCLIHooks(e.ctx); err != nil {
		t.Errorf("heal err = %v", err)
	}
	if s := e.b.RemoteGuard().Script(); s != killguard.RemoteScript() || strings.Contains(s, "__") {
		t.Errorf("remote kill guard = %q", s)
	}
	if _, ok := (StartRoutes{B: e.b}).Herdr(e.ctx, LocalHost, "s", nil); ok {
		t.Error("沒接線卻拿到 herdr client")
	}
	if (StopRuntime{B: e.b}).StopPreview(e.ctx, "b", nil) {
		t.Error("沒接線的 StopPreview 回成功")
	}

	fa := &fakeAPIBots{}
	e.b.Peers.StopAPIBots = func() stop.APIBots { return fa }
	for exit, notRecorded := range map[queue.RunExit]bool{queue.ExitRecorded: false, queue.ExitTurnOwed: false, queue.ExitAlreadyEnded: false, queue.ExitNotRecorded: true} {
		e.b.Peers.MarkRunExited = func(context.Context, ports.RunID, string) queue.RunExit { return exit }
		if got := (&Run{Base: e.b}).MarkRunExited(e.ctx, "r", "x"); got != notRecorded {
			t.Errorf("exit %v：notRecorded = %v", exit, got)
		}
	}
	if !api.RecoveryReady() {
		t.Error("接線後 RecoveryReady 沒轉送")
	}
	if _, err := api.BeginStop(e.ctx, stop.APIRunKey{}, stop.APIBeginStopMode{}); err != nil || len(fa.calls) != 1 {
		t.Errorf("BeginStop 沒轉送：%v %v", err, fa.calls)
	}
}

func TestEventsReachTheSink(t *testing.T) {
	e := newEnv(t)
	bot := "b"
	StartEvents{B: e.b}.Emit(e.ctx, "bot_changed", &bot, map[string]any{"z": 1, "a": 2})
	if err := (statusEmitter{e.b}).BotStatusChanged(e.ctx, "b"); err != nil {
		t.Fatal(err)
	}
	evs := e.host.EventSink.EventsSnapshot()
	if len(evs) != 1 || evs[0].Kind != "bot_changed" || evs[0].PayloadJSON != `{"a":2,"z":1}` {
		t.Errorf("events = %+v", evs)
	}
	if got := e.host.EventSink.StatusChangesSnapshot(); !slices.Contains(got, "b") {
		t.Errorf("status changes = %v", got)
	}
}

func TestStopTrashAttachmentsDirIsUnderTheDataDir(t *testing.T) {
	e := newEnv(t)
	if got := (StopTrash{B: e.b}).AttachmentsDir("b"); got != e.b.DataDir+"/attachments/b" {
		t.Errorf("dir = %q", got)
	}
	trash := StopTrash{B: e.b}
	outside := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, moved, err := trash.MoveIn(e.ctx, "b", stop.TrashShareWorkspace, outside); err == nil || moved {
		t.Errorf("shadow 模式把資料目錄外的工作區搬走了：%v %v", moved, err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("資料目錄外的工作區不見了：%v", err)
	}
	dir := filepath.Join(e.b.DataDir, "bots", "b")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	to, moved, err := trash.MoveIn(e.ctx, "b", stop.TrashBotDir, dir)
	if err != nil || !moved || !strings.HasPrefix(to, bottrash.Root(e.b.DataDir)) {
		t.Fatalf("MoveIn = %q %v %v", to, moved, err)
	}
	if _, moved, err := trash.MoveIn(e.ctx, "b", stop.TrashBotDir, dir); err != nil || moved {
		t.Errorf("不存在的目錄 = %v %v", moved, err)
	}
	trash.GC(e.ctx)
	if _, err := os.Stat(to); err != nil {
		t.Errorf("沒過期的那一份被清了：%v", err)
	}
}

func TestPendingPortsFailClosedUntilTheyAreWired(t *testing.T) {
	e := newEnv(t)
	rt := *e.b.RT
	rt.HostRuntime, rt.Transcripts, rt.ConfigReader, rt.EventSink, rt.Maintenance = nil, nil, nil, nil, nil
	b := Base{RT: &rt, Store: e.b.Store, State: e.b.State, Auth: LateAuthority{}, Holds: e.b.Holds, Intents: e.b.Intents,
		DataDir: e.b.DataDir, LocalSession: "s", Counts: e.b.Counts, Peers: &Peers{}}
	if _, err := Build(&b, Options{ReadDB: e.ro}); err != nil {
		t.Fatalf("ports 還沒到位時建不起來：%v", err)
	}
	if ok, err := (LateHostRuntime{B: &b}).IsConnected(e.ctx, ports.HostFence{}, "s"); ok || err == nil {
		t.Errorf("HostRuntime = %v %v", ok, err)
	}
	if _, _, err := (LateTranscripts{B: &b}).LocalCodexRolloutPath(e.ctx, "b", "s"); err == nil {
		t.Error("Transcripts 沒接線卻沒回錯")
	}
	if _, err := (LateConfig{B: &b}).Snapshot(e.ctx); err == nil {
		t.Error("ConfigReader 沒接線卻沒回錯")
	}
	if err := (statusEmitter{&b}).BotStatusChanged(e.ctx, "b"); err == nil {
		t.Error("EventSink 沒接線卻沒回錯")
	}
	if f, err := (StartHosts{B: &b}).Fence(e.ctx, LocalHost); f != nil || err == nil {
		t.Errorf("hostauth 沒接線卻給了 fence：%v %v", f, err)
	}
	ran := false
	current, err := (StopHosts{LateHostRuntime{B: &b}}).RunIfCurrent(e.ctx, ports.HostFence{}, func(context.Context) error { ran = true; return nil })
	if current || ran || err == nil {
		t.Errorf("hostauth 沒接線卻執行了：%v %v %v", current, ran, err)
	}
	if lc := (StartPrompts{B: &b}).MaintenanceRefusal(e.ctx); lc == nil {
		t.Error("maintenance 沒接線卻放行")
	}
	rt.HostRuntime = e.host.HostRuntime
	if ok, err := (LateHostRuntime{B: &b}).IsConnected(e.ctx, e.localFence(), "s"); !ok || err != nil {
		t.Errorf("接上後 HostRuntime = %v %v", ok, err)
	}
}

func TestOnChildBlockedMarksTheChildWorkingUntilTheAlertSettles(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	ctx, cancel := context.WithCancel(e.ctx)
	r.OnChildBlocked(ctx, e.run())
	if !r.AlertState.IsWorking("b") {
		t.Error("通知工作沒有登記")
	}
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for r.AlertState.IsWorking("b") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if r.AlertState.IsWorking("b") {
		t.Error("ctx 結束後通知工作沒有收掉")
	}
}

func TestDefaultConnectedIsSharedWithTheSyncDeps(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	r.SetDefaultConnected(e.ctx, true)
	if !r.DefaultConnected.Get() {
		t.Error("SetDefaultConnected 沒寫到同一顆旗標")
	}
}

func TestUnwiredDependenciesFailAsPortUnavailable(t *testing.T) {
	b := &Base{RT: &ports.RuntimeSet{}, Peers: &Peers{}}
	ctx := context.Background()
	unavailable := &ports.PortError{Kind: ports.PortUnavailable}
	_, cfg := LateConfig{B: b}.AgentsFresh(ctx)
	_, hr := LateHostRuntime{B: b}.CurrentFence(ctx, LocalHost)
	_, _, tr := LateTranscripts{B: b}.ReadSessionTranscript(ctx, "b", "claude", "s", nil, 1)
	_, ev := LateEvents{B: b}.Emit(ctx, ports.EventEnvelope{})
	_, au := LateAuthority{}.Fence(ctx, LocalHost)
	_, _, child := StartChildOps{B: b}.ClientForRun(ctx, db.Run{})
	for name, err := range map[string]error{"ConfigReader": cfg, "HostRuntime": hr, "Transcripts": tr, "EventSink": ev, "hostauth": au, "StartChildOps": child} {
		if !errors.Is(err, unavailable) {
			t.Errorf("%s 未接線要回 PortUnavailable：%v", name, err)
		}
	}
	if !errors.Is(child, ErrNotWired) {
		t.Errorf("StartChildOps 未接線要仍可用 ErrNotWired 判斷：%v", child)
	}
}
