package poller

import (
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
)

const agyRule = "────────────────────────────────────────────────────────"

func agyIdleScreen() string {
	return "● 做完了 ALPHA\n" + agyRule + "\n>\n" + agyRule + "\n  Gemini 3.8 Flash · high\n"
}

func agyBusyScreen(t *testing.T) string {
	t.Helper()
	return agyBusyScreenText
}

type agyF struct {
	e   *fbEnv
	bot string
	run string
}

func agyFixture(t *testing.T, name string) agyF {
	e := newFB(t)
	bot := e.bot(name, "agy")
	run := e.fakeRun(bot)
	e.setScreen(bot, agyIdleScreen())
	return agyF{e: e, bot: bot, run: run}
}

func (f agyF) runRow() db.Run {
	f.e.t.Helper()
	var r *db.Run
	if err := f.e.store.Read(func(q db.CoreConn) (err error) {
		r, err = db.Fetch[db.Run](f.e.ctx, q, f.run)
		return err
	}); err != nil || r == nil {
		f.e.t.Fatalf("run %v %v", r, err)
	}
	return *r
}

func (f agyF) notIdle(turn string) {
	f.e.t.Helper()
	if err := f.e.host.agyBusy.RecordNotIdle(f.e.ctx, f.runRow(), turn, nil); err != nil {
		f.e.t.Fatal(err)
	}
}

func (f agyF) statusline(r agybusy.Report) {
	f.e.t.Helper()
	f.e.clock.Advance(time.Second)
	if _, err := f.e.host.agyBusy.ApplyStatusline(f.e.ctx, f.runRow(), r); err != nil {
		f.e.t.Fatal(err)
	}
}

func TestFullyIdleFalseStopKeepsTheTurnInFlightThroughTheFallback(t *testing.T) {
	f := agyFixture(t, "agy-nonidle")
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	f.notIdle(a)
	eq(t, f.e.status(a), "in_flight", "fullyIdle:false 不收回合")
	if f.e.try(f.run, a) {
		t.Fatal("畫面看起來閒置，但證據還在：備援不收")
	}
	eq(t, f.e.status(a), "in_flight", "status")
}

func TestEvidenceFromAnOldTurnDoesNotAffectANewTurn(t *testing.T) {
	f := agyFixture(t, "agy-nonidle")
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	f.notIdle(a)
	if !f.e.host.agyBusy.Holds(f.run, a) {
		t.Fatal("holds a")
	}
	if err := f.e.store.Write(f.e.ctx, func(q db.CoreConn) error {
		_, err := turnctl.SetStatusOn(f.e.ctx, q, a, "in_flight", "completed", "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b := f.e.aTurn(f.bot, f.run, "in_flight")
	if f.e.host.agyBusy.Holds(f.run, b) {
		t.Fatal("holds b")
	}
	if !f.e.try(f.run, b) {
		t.Fatal("not closed")
	}
	eq(t, f.e.status(b), "completed_fallback", "status")
}

func TestWorkingAndIdleAgainIsNotProofThatTheBackgroundWorkIsDone(t *testing.T) {
	f := agyFixture(t, "agy-nonidle")
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	f.notIdle(a)
	if f.e.try(f.run, a) {
		t.Fatal("closed")
	}
	eq(t, f.e.status(a), "in_flight", "status")
}

func TestABusyAgyScreenBlocksTheFallbackEvenWithoutHookEvidence(t *testing.T) {
	f := agyFixture(t, "agy-nonidle")
	f.e.setScreen(f.bot, agyBusyScreen(t))
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	if f.e.try(f.run, a) {
		t.Fatal("closed")
	}
	eq(t, f.e.status(a), "in_flight", "status")
}

func TestStatuslineTaskCountAndAgentStateHoldTheTurnThenReleaseWhenIdleAndZeroTasks(t *testing.T) {
	f := agyFixture(t, "agy-nonidle")
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	f.statusline(agybusy.Report{AgentState: "idle", TaskCount: 1})
	if !f.e.host.agyBusy.Holds(f.run, a) {
		t.Fatal("task_count > 0 必須擋住備援")
	}
	if f.e.try(f.run, a) {
		t.Fatal("closed")
	}
	eq(t, f.e.status(a), "in_flight", "status")
	f.notIdle(a)
	f.statusline(agybusy.Report{AgentState: "idle", TaskCount: 0})
	if f.e.host.agyBusy.Holds(f.run, a) {
		t.Fatal("statusLine 回報 idle + task_count=0 解除忙碌證據")
	}
	if !f.e.try(f.run, a) {
		t.Fatal("not closed")
	}
	eq(t, f.e.status(a), "completed_fallback", "status")
}

func agyQuotaScreen() string {
	return "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in\n1h5m40s.\nError ID: aaae52fd-1\n" + agyRule + "\n>\n" + agyRule + "\n? for shortcuts   auto · Gemini 4 Carbon · high\n"
}

func TestAnAgyQuotaBannerClosesTheTurnAsALimitHitEvenWhileHooksAreQuietOrBusy(t *testing.T) {
	f := agyFixture(t, "agy-nonidle")
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	f.notIdle(a)
	f.e.setScreen(f.bot, agyQuotaScreen())
	if !f.e.try(f.run, a) {
		t.Fatal("撞限橫幅就收，不再輪詢")
	}
	eq(t, f.e.status(a), "failed", "status")
	if len(f.e.host.marked) != 1 || !strings.HasPrefix(f.e.host.marked[0], "agy:"+f.bot+":") || !strings.Contains(f.e.host.marked[0], "Individual quota reached") {
		t.Fatalf("記了 quota limit_hit: %v", f.e.host.marked)
	}
}

func TestAnAgyIdleScreenWithoutAQuotaBannerIsUnchanged(t *testing.T) {
	f := agyFixture(t, "agy-nonidle")
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	if !f.e.try(f.run, a) {
		t.Fatal("not closed")
	}
	eq(t, f.e.status(a), "completed_fallback", "status")
	if len(f.e.host.marked) != 0 {
		t.Fatalf("%v", f.e.host.marked)
	}
}

const agyBusyScreenText = "○ Running (wait-log.py --timeout 540 · 12s)\n" + agyRule + "\n>\n" + agyRule + "\n● [09:18:37] wait-log.py running\nesc to cancel   Gemini 3.8 Flash · high · 1 task(s) · /tasks\n"

func (f agyF) hookAt(at time.Time) {
	f.e.exec("INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at) VALUES (?,?,'agy','http','{}',?)", db.NewULID(), f.bot, at.UTC().Format(time.RFC3339))
}

func (f agyF) bindTranscript(text string) {
	f.e.host.mu.Lock()
	defer f.e.host.mu.Unlock()
	f.e.host.agyText[f.run] = text
}

func TestRecentAgyHooksKeepTheFallbackFromClosingTheTurnAndALongSilenceLetsIt(t *testing.T) {
	f := agyFixture(t, "agy-activity")
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	f.hookAt(time.Now().Add(-30 * time.Second))
	if f.e.try(f.run, a) {
		t.Fatal("30 秒前才有 hook：agy 還在做事，不收")
	}
	eq(t, f.e.status(a), "in_flight", "status")
	f.e.exec("DELETE FROM hook_events")
	f.hookAt(time.Now().Add(-4 * time.Minute))
	if !f.e.try(f.run, a) {
		t.Fatal("4 分鐘沒有任何 hook：才動用終端備援")
	}
	eq(t, f.e.status(a), "completed_fallback", "status")
}

func TestTheFallbackClosesAnAgyTurnWithTheTranscriptReplyNotTheScreen(t *testing.T) {
	f := agyFixture(t, "agy-activity")
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	now := time.Now()
	f.bindTranscript(strings.Join([]string{agyUser(0, now, "派工"), agyToolStep(1, now), agyAnswer(2, now, "最後的答案 ALPHA")}, "\n"))
	f.hookAt(now)
	if !f.e.try(f.run, a) {
		t.Fatal("not closed")
	}
	eq(t, f.e.status(a), "completed", "status")
	rows := f.e.replyRows(a)
	if len(rows) != 1 || rows[0] != [3]string{"最後的答案 ALPHA", "transcript", "0"} {
		t.Fatalf("%v", rows)
	}
}

func TestAfterARestartWithNoHookMemoryAWorkingTranscriptStillHoldsAndAFinishedOneCloses(t *testing.T) {
	f := agyFixture(t, "agy-activity")
	a := f.e.aTurn(f.bot, f.run, "in_flight")
	now := time.Now()
	working := strings.Join([]string{agyUser(0, now, "派工"), agyAnswer(1, now, "我先看一下"), agyToolStep(2, now)}, "\n")
	f.bindTranscript(working)
	if f.e.try(f.run, a) {
		t.Fatal("transcript 最後一步還是工具呼叫：不收")
	}
	eq(t, f.e.status(a), "in_flight", "status")
	f.bindTranscript(working + "\n" + agyRec(3, "GENERIC", now, map[string]any{"content": "tool output"}) + "\n" + agyAnswer(4, now, "做完了"))
	if !f.e.try(f.run, a) {
		t.Fatal("not closed")
	}
	eq(t, f.e.status(a), "completed", "status")
	eq(t, f.e.one("SELECT source FROM messages WHERE turn_id = ? AND role = 'assistant'", a), "transcript", "source")
}
