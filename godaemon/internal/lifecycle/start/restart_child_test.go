package start

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *env) endedRunWithSession(bot, sid string) {
	e.t.Helper()
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, ended_at, native_session_id) VALUES (?,?,'exited','idle','2020-01-01T00:00:00Z','2020-01-01T00:01:00Z',?)", db.NewULID(), bot, sid)
}

func TestAChildThatWillNotExitGetsItsRunBack(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, run := e.botWithRun("child", "claude", "idle")
	e.sw.herdr.stubborn = true
	_, err := e.svc.RestartChildInPane(context.Background(), kid.ID)
	if lcKind(err) != ports.LcUpstream {
		t.Fatal(err)
	}
	r := e.activeRun(kid.ID)
	if r == nil || r.ID != run || r.State != "running" || r.EndedAt != nil {
		t.Fatal(r)
	}
	if slices.Contains(e.sw.herdr.methods(), "pane.close") || slices.Contains(e.sw.herdr.methods(), "agent.start") {
		t.Fatal(e.sw.herdr.methods())
	}
	if e.seen("back_to_running:"+run) != 1 {
		t.Fatal(e.events)
	}
}

func TestAChildRestartedInItsPaneComesBackOnTheSamePane(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, run := e.botWithRun("child", "claude", "idle")
	old := e.activeRun(kid.ID)
	got, err := e.svc.RestartChildInPane(context.Background(), kid.ID)
	if err != nil {
		t.Fatal(err)
	}
	if e.runState(run) != "stopped" || e.runState(got) != "running" {
		t.Fatal(e.runState(run), e.runState(got))
	}
	n := e.activeRun(kid.ID)
	if str(n.PaneID) != str(old.PaneID) || str(n.AgentName) != str(old.AgentName) || n.Adopted != 1 {
		t.Fatal(n)
	}
	for _, want := range []string{"grace:" + kid.ID, "hold:" + kid.ID, "unhold:" + kid.ID, "fail_in_flight:" + run, "name_taken_cleared:" + kid.ID, "grace_cleared:" + kid.ID, "capture:" + got} {
		if e.seen(want) != 1 {
			t.Fatalf("%s missing: %v", want, e.events)
		}
	}
}

func TestAQueuedDispatchSurvivesAChildRestartBecauseTheHoldCoversTheGap(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, _ := e.botWithRun("child", "claude", "idle")
	if _, err := e.svc.RestartChildInPane(context.Background(), kid.ID); err != nil {
		t.Fatal(err)
	}
	hold, unhold, start := -1, -1, -1
	for i, ev := range e.events {
		switch ev {
		case "hold:" + kid.ID:
			hold = i
		case "unhold:" + kid.ID:
			unhold = i
		}
	}
	for i, m := range e.sw.herdr.methods() {
		if m == "agent.start" {
			start = i
		}
	}
	if hold < 0 || unhold <= hold || start < 0 || e.seen("revoke_orphaned:"+kid.ID) != 0 {
		t.Fatal(e.events)
	}
}

func TestACodexChildRestartKeepsItsProcessAndScreenGuards(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, _ := e.botWithRun("child", "codex", "idle")
	if _, err := e.svc.RestartChildInPane(context.Background(), kid.ID); err != nil {
		t.Fatal(err)
	}
	args := lastStartArgs(e)
	for _, g := range codexPaneGuardArgs("codex") {
		if !slices.Contains(args, g) {
			t.Fatalf("%s missing: %v", g, args)
		}
	}
	if len(codexPaneGuardArgs("codex")) == 0 {
		t.Fatal("codex has guards")
	}
}

func TestACodexChildRestartedInItsPaneIsRecordedIdleOnceReady(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, _ := e.botWithRun("child", "codex", "idle")
	got, err := e.svc.RestartChildInPane(context.Background(), kid.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s := e.values("SELECT agent_status FROM runs WHERE id=?", got)[0]; s != string(herdr.StatusIdle) {
		t.Fatalf("ready 之後要記下折過的狀態，不能留在 unknown：%s", s)
	}
}

func TestAnAgyChildRestartedInItsPaneReopensItsConversation(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, _ := e.botWithRun("child", "agy", "idle")
	e.endedRunWithSession(kid.ID, agySID)
	if _, err := e.svc.RestartChildInPane(context.Background(), kid.ID); err != nil {
		t.Fatal(err)
	}
	args := lastStartArgs(e)
	if !slices.Contains(args, "--conversation="+agySID) || slices.Contains(args, "-c") {
		t.Fatal(args)
	}
	if notes := e.systemNotes(e.conv(kid.ID)); len(notes) != 0 {
		t.Fatalf("接回了就沒有說明：%v", notes)
	}
}

func TestAnAgyChildWithAnUnusableRecordedIDStartsFreshAndSaysSo(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, _ := e.botWithRun("child", "agy", "idle")
	e.endedRunWithSession(kid.ID, "not a valid id; rm -rf")
	if _, err := e.svc.RestartChildInPane(context.Background(), kid.ID); err != nil {
		t.Fatal(err)
	}
	for _, a := range lastStartArgs(e) {
		if a == "-c" || strings.HasPrefix(a, "--conversation") {
			t.Fatal(a)
		}
	}
	notes := e.systemNotes(e.conv(kid.ID))
	if !slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, "接不回") }) {
		t.Fatal(notes)
	}
}

func TestAChildWhoseNameIsStillTakenIsKeptAndHeld(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, _ := e.botWithRun("child", "claude", "idle")
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "agent_name_taken", Message: "taken"}
	_, err := e.svc.RestartChildInPane(context.Background(), kid.ID)
	b := lcBody(err)
	if r, _ := reasonBusy(t, err); r != "agent_name_taken" {
		t.Fatal(r)
	}
	if e.runState(b["run_id"].(string)) != "running" || e.seen("name_taken_hold:"+str(e.activeRun(kid.ID).AgentName)) != 1 {
		t.Fatal(e.events)
	}
}

func TestAChildWhoseStartFailsIsEndedAndItsGraceCleared(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, _ := e.botWithRun("child", "claude", "idle")
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "boom", Message: "boom"}
	if _, err := e.svc.RestartChildInPane(context.Background(), kid.ID); err == nil {
		t.Fatal("want error")
	}
	if e.activeRun(kid.ID) != nil || e.seen("grace_cleared:"+kid.ID) != 1 {
		t.Fatal(e.events)
	}
}

func TestAChildWhosePaneVanishesMidRestartIsEnded(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, run := e.botWithRun("child", "claude", "idle")
	e.sw.herdr.mu.Lock()
	e.sw.herdr.tabs = nil
	e.sw.herdr.mu.Unlock()
	_, err := e.svc.RestartChildInPane(context.Background(), kid.ID)
	if lcKind(err) != ports.LcBad || e.runState(run) != "exited" {
		t.Fatal(err, e.runState(run))
	}
}

func TestOnlyAChildRestartsInItsPane(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	bot, _ := e.botWithRun("user", "claude", "idle")
	if _, err := e.svc.RestartChildInPane(context.Background(), bot.ID); lcKind(err) != ports.LcBad {
		t.Fatal(err)
	}
	noInterrupt(t, e)
}

func cancelOn(e *env, method string, nth int) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	seen := 0
	e.sw.herdr.onCall = func(m string) {
		if m == method {
			seen++
			if seen == nth {
				cancel()
			}
		}
	}
	return ctx
}

func TestAChildRestartFinishesAfterTheCallerCancelsMidCtrlC(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, run := e.botWithRun("child", "claude", "idle")
	ctx := cancelOn(e, "agent.send_keys", 1)
	got, err := e.svc.RestartChildInPane(ctx, kid.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil || e.runState(run) != "stopped" || e.runState(got) != "running" {
		t.Fatal(ctx.Err(), e.runState(run), e.runState(got))
	}
	if strings.Count(strings.Join(e.sw.herdr.methods(), ","), "agent.send_keys") != 2 {
		t.Fatal(e.sw.herdr.methods())
	}
}

func TestAStubbornChildGetsItsRunBackEvenWhenTheCallerCancels(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, run := e.botWithRun("child", "claude", "idle")
	e.sw.herdr.stubborn = true
	ctx := cancelOn(e, "agent.send_keys", 1)
	if _, err := e.svc.RestartChildInPane(ctx, kid.ID); lcKind(err) != ports.LcUpstream {
		t.Fatal(err)
	}
	if r := e.activeRun(kid.ID); r == nil || r.ID != run || r.State != "running" {
		t.Fatal(r)
	}
	if e.seen("back_to_running:"+run) != 1 {
		t.Fatal(e.events)
	}
}

func TestAChildRestartRetriesItsStartAfterTheCallerCancels(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, run := e.botWithRun("child", "claude", "idle")
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "x", Message: "pane is not an available shell"}
	ctx := cancelOn(e, "agent.start", 1)
	got, err := e.svc.RestartChildInPane(ctx, kid.ID)
	if err != nil {
		t.Fatal(err)
	}
	if e.runState(run) != "stopped" || e.runState(got) != "running" {
		t.Fatal(e.runState(run), e.runState(got))
	}
	if strings.Count(strings.Join(e.sw.herdr.methods(), ","), "agent.start") != 2 {
		t.Fatal(e.sw.herdr.methods())
	}
}

type brokenGrace struct{ ChildSafety }

func (brokenGrace) ClearRetirementGrace(context.Context, ports.BotID) error {
	return context.Canceled
}

func TestRestartEndsRunEvenWhenGraceCleanupFails(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	kid, _ := e.botWithRun("child", "claude", "idle")
	e.svc.d.ChildSafety = brokenGrace{e.svc.d.ChildSafety}
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "boom", Message: "boom"}
	if _, err := e.svc.RestartChildInPane(context.Background(), kid.ID); err == nil || e.activeRun(kid.ID) != nil {
		t.Fatal(err, e.events)
	}
}
