package agybusy

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agyinsert"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','agy','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('a','c','r','web','in_flight','ok','2026-12-03T09:00:00.000Z');
`

type env struct {
	*Tracker
	t     *testing.T
	raw   *sql.DB
	store *db.CoreStore
	clock *portstest.FakeClock
}

func setup(t *testing.T) env {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	clock := portstest.NewFakeClock(at(100).UnixMilli())
	return env{Tracker: New(store, clock, agyinsert.NewHeld()), t: t, raw: raw, store: store, clock: clock}
}

func at(secs int) time.Time {
	return time.Date(2026, 12, 3, 10, 0, secs, 0, time.UTC)
}

func ptr[T any](v T) *T { return &v }

func (e env) restart() env {
	e.Tracker = New(e.store, e.clock, agyinsert.NewHeld())
	return e
}

func (e env) run() db.Run {
	e.t.Helper()
	var run *db.Run
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, "r")
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return *run
}

func (e env) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e env) stored() (v sql.NullInt64) {
	e.t.Helper()
	e.must(e.raw.QueryRow("SELECT agy_not_idle_at FROM turns WHERE id='a'").Scan(&v))
	return v
}

func (e env) status(report Report) {
	e.t.Helper()
	run := e.run()
	rich := `{"agent_state":"` + report.AgentState + `","task_count":` + itoa(report.TaskCount) + `}`
	ok, err := e.ApplyStatusline(ctx, run, report)
	e.must(err)
	if ok {
		_, err = e.raw.Exec("UPDATE runs SET status_json=? WHERE id='r'", e.StampReportedAt("r", rich, run.StatusJSON, report.ReportedAt, true))
		e.must(err)
	}
}

func itoa(n uint32) string { return string(rune('0' + n)) }

func idle(secs int) Report { return Report{AgentState: "idle", ReportedAt: ptr(at(secs))} }

func TestEvidenceBelongsToItsTurnOnly(t *testing.T) {
	e := setup(t)
	e.must(e.RecordNotIdle(ctx, e.run(), "a", nil))
	if !e.Holds("r", "a") || e.Holds("r", "b") {
		t.Fatal("bound to the exact turn")
	}
}

func TestStatuslineTaskCountHoldsThenReleasesWhenIdleAndZeroTasks(t *testing.T) {
	e := setup(t)
	e.status(Report{AgentState: "IDLE", TaskCount: 1, ReportedAt: ptr(at(0))})
	if !e.Holds("r", "a") || !e.stored().Valid {
		t.Fatal("task_count > 0 holds and is stored")
	}
	if _, ok := e.WaitingOnBackground("r", "a"); !ok {
		t.Fatal("waiting on background")
	}
	e.status(idle(10))
	if e.Holds("r", "a") || e.stored().Valid {
		t.Fatal("newer idle releases")
	}
}

func TestALateFalseOlderThanANewerIdleStatusNeverLocksTheTurnEvenAfterARestart(t *testing.T) {
	e := setup(t)
	e.status(idle(0))
	e.status(idle(20))
	e = e.restart()
	e.must(e.RecordNotIdle(ctx, e.run(), "a", ptr(at(10))))
	if e.Holds("r", "a") || e.stored().Valid {
		t.Fatal("older false must not stick")
	}
	held, err := e.restart().IsHeldStored(ctx, e.run(), "a")
	if err != nil || held {
		t.Fatal(held, err)
	}
}

func TestAnOlderIdleStopDoesNotOverrideANewerFalseStop(t *testing.T) {
	e := setup(t)
	e.must(e.RecordNotIdle(ctx, e.run(), "a", ptr(at(20))))
	for secs, want := range map[int]bool{10: true, 30: false} {
		got, err := e.StopPredatesEvidence(ctx, e.run(), ptr(at(secs).Format(time.RFC3339)))
		if err != nil || got != want {
			t.Fatal(secs, got, err)
		}
	}
	if got, err := e.StopPredatesEvidence(ctx, e.run(), nil); err != nil || got {
		t.Fatal(got, err)
	}
}

func TestEvidenceSurvivesARestartAndClearStoredDropsIt(t *testing.T) {
	e := setup(t)
	e.status(Report{AgentState: "working", TaskCount: 2, ReportedAt: ptr(at(0))})
	e = e.restart()
	held, err := e.IsHeldStored(ctx, e.run(), "a")
	if err != nil || !held {
		t.Fatal(held, err)
	}
	e.must(e.Restore(ctx, e.run()))
	if !e.Holds("r", "a") {
		t.Fatal("restored")
	}
	e.must(e.ClearStored(ctx, "r"))
	if e.Holds("r", "a") || e.stored().Valid || !strings.Contains(*e.run().StatusJSON, `"agent_state":"idle"`) {
		t.Fatal(*e.run().StatusJSON)
	}
	if held, err := e.restart().IsHeldStored(ctx, e.run(), "a"); err != nil || held {
		t.Fatal(held, err)
	}
}

func TestOnlyAFailedAgyTurnClearsItsRun(t *testing.T) {
	e := setup(t)
	e.must(e.RecordNotIdle(ctx, e.run(), "a", nil))
	e.must(e.ClearForFailedTurn(ctx, "a"))
	if !e.Holds("r", "a") {
		t.Fatal("still in flight")
	}
	_, err := e.raw.Exec("UPDATE turns SET status='failed' WHERE id='a'")
	e.must(err)
	e.must(e.ClearForFailedTurn(ctx, "a"))
	if e.Holds("r", "a") || e.stored().Valid {
		t.Fatal("cleared")
	}
}

func TestAnInsertMakesTheOldIdleStaleUntilANewerReport(t *testing.T) {
	e := setup(t)
	e.status(idle(0))
	e.NoteInserted("r")
	if s, _ := e.LiveState("r"); s.IsWaitingForInput() {
		t.Fatal("idle from before the insert")
	}
	e.clock.Advance(time.Minute)
	e.status(idle(120))
	if s, _ := e.LiveState("r"); !s.IsWaitingForInput() {
		t.Fatal("newer report")
	}
	if e.NoteStatusline("r", Report{AgentState: "working", ReportedAt: ptr(at(1))}) {
		t.Fatal("older report is refused")
	}
}

func TestTheReportedAtStampIsKeptForAnUnchangedStatusWithinThirtySeconds(t *testing.T) {
	e := setup(t)
	prev := `{"agent_state":"working","agm_state_at":"2026-12-03T10:00:00.000Z"}`
	stamp := func(rich string, secs int, refresh bool) string {
		return e.StampReportedAt("r", rich, &prev, ptr(at(secs)), refresh)
	}
	if got := stamp(`{"agent_state":"working"}`, 29, false); got != `{"agent_state":"working","agm_state_at":"2026-12-03T10:00:00.000Z"}` {
		t.Fatal(got)
	}
	if got := stamp(`{"agent_state":"working"}`, 30, false); !strings.Contains(got, "10:00:30.000Z") {
		t.Fatal(got)
	}
	prev = `{"agent_state":"idle","agm_state_at":"2026-12-03T10:00:00.000Z"}`
	if got := stamp(`{"agent_state":"idle"}`, 5, true); !strings.Contains(got, "10:00:05.000Z") {
		t.Fatal(got)
	}
	if got := stamp("not json", 5, false); got != "not json" {
		t.Fatal(got)
	}
}

func TestABusyScreenOrABackgroundTaskFooterHoldsWithoutAnyReport(t *testing.T) {
	e := setup(t)
	rule := strings.Repeat("─", 56)
	box := rule + "\n>\n" + rule + "\n"
	if e.ShouldHold(ctx, e.run(), "a", "done\n"+box+"  Gemini 3.8 Flash · high\n") {
		t.Fatal("idle screen")
	}
	if !e.ShouldHold(ctx, e.run(), "a", "○ Running (x · 1s)\n"+box) {
		t.Fatal("busy screen")
	}
	if !e.ShouldHold(ctx, e.run(), "a", "done\n"+box+"  Gemini 3.8 Flash · high · 1 task(s) · /tasks\n") {
		t.Fatal("task footer")
	}
	e.RetainRuns(nil)
	if _, ok := e.LiveState("r"); ok {
		t.Fatal("retained")
	}
}

func TestRetainingRunsAlsoForgetsHeldInsertReasons(t *testing.T) {
	store, _ := testdb.ShadowStore(t, "")
	held := agyinsert.NewHeld()
	why := "foreground_busy"
	held.Note("gone", &why)
	held.Note("kept", &why)
	New(store, portstest.NewFakeClock(0), held).RetainRuns([]ports.RunID{"kept"})
	if _, ok := held.Code("gone"); ok {
		t.Fatal("inactive run is forgotten")
	}
	if _, ok := held.Code("kept"); !ok {
		t.Fatal("active run is kept")
	}
}

func TestWaitingSubagentIsBusyAndConfirmationPending(t *testing.T) {
	e := setup(t)
	e.status(Report{AgentState: "idle", SubagentWaiting: true, ReportedAt: ptr(at(0))})
	if !e.Holds("r", "a") {
		t.Fatal("waiting subagent must hold the turn")
	}
	if !e.ToolConfirmationPending("r") {
		t.Fatal("waiting subagent must count as confirmation pending")
	}
	state, ok := e.LiveState("r")
	if !ok || !state.SubagentWaiting || state.IsFullyIdle() || state.IsWaitingForInput() {
		t.Fatalf("live state %+v %v", state, ok)
	}
	stored, ok := FromStatusJSON(ptr(`{"agent_state":"idle","tool_confirmation_pending":false,"subagents":[{"status":"waiting"}]}`))
	if !ok || !stored.SubagentWaiting || stored.IsBusy() != true || stored.IsFullyIdle() {
		t.Fatalf("stored state %+v %v", stored, ok)
	}
	e.status(Report{AgentState: "idle", ReportedAt: ptr(at(1))})
	if e.Holds("r", "a") || e.ToolConfirmationPending("r") {
		t.Fatal("cleared waiting subagent must release the hold")
	}
}
