package recheck

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestRecheckStatusReadsFourTerminalComposers(t *testing.T) {
	t.Parallel()
	for kind, screen := range map[string]string{"claude": claudeIdle, "codex": codexIdle, "grok": grokIdle, "agy": agyIdle} {
		f := newFixture(t, kind, "idle", screen)
		res := f.check()
		if res["outcome"] != "idle" || res["changed"].(map[string]any)["status"] != false {
			t.Fatalf("%s: %v", kind, res)
		}
		f.assertNoKeys()
	}
}

func TestRecheckNeverWritesTurnsOrMessagesItself(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ kind, status, screen, outcome string }{
		{"claude", "idle", claudeIdle, "turn_open"},
		{"claude", "working", claudeBusy, "working"},
		{"claude", "working", claudeIdle, "turn_open"},
		{"codex", "idle", codexIdle, "turn_open"},
		{"codex", "blocked", codexIdle, "turn_open"},
		{"grok", "idle", grokIdle, "turn_open"},
		{"grok", "unknown", grokIdle, "turn_open"},
		{"agy", "idle", agyIdle, "turn_open"},
		{"agy", "idle", agyBackground, "background"},
		{"agy", "idle", agyDead, "unreadable"},
	} {
		f := newFixture(t, c.kind, c.status, c.screen)
		flight := f.turn("in_flight", "ok", 0)
		f.turn("queued", "pending", 0)
		before := f.rows()
		for range 2 {
			res := f.check()
			if res["outcome"] != c.outcome || res["turn_id"] != flight || res["changed"].(map[string]any)["turn"] != false || res["queued_scheduled"] != false {
				t.Fatalf("%s %s: %v", c.kind, c.status, res)
			}
		}
		if !eqRows(f.rows(), before) {
			t.Fatalf("%s %s: rows changed", c.kind, c.status)
		}
		f.assertNoKeys()
	}
}

func (f *fixture) stopHook() {
	f.exec("INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at) VALUES('h1','b','claude','http',?,'2026-12-10T00:00:09.000Z')",
		`{"hook_event_name":"Stop","session_id":"session-1","last_assistant_message":"Done"}`)
}

func TestRecheckLetsTheInboxWorkerSettleAStopThatIsAlreadyStored(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", claudeIdle)
	flight := f.turn("in_flight", "ok", 0)
	f.stopHook()
	before := f.rows()
	waiting := f.check()
	if waiting["reason"] != "hook_activity" || !eqRows(f.rows(), before) {
		t.Fatalf("waiting: %v", waiting)
	}
	if f.inbox.wakes == 0 {
		t.Fatal("the wait must wake the inbox worker")
	}
	if f.recon.calls != 0 || f.pollers.Has("r") || len(f.client.methods()) != 0 || f.queue.take("b") != 0 {
		t.Fatalf("while a hook is still unprocessed nothing else runs: reconcile %d, pollers %v, herdr %v", f.recon.calls, f.pollers.calls(), f.client.methods())
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		f.inbox.start(func() {
			f.exec("UPDATE hook_events SET processed_at='x' WHERE processed_at IS NULL")
			f.exec("UPDATE turns SET status='completed', completed_at='y' WHERE id=? AND status='in_flight'", flight)
			f.exec("INSERT OR IGNORE INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('m1','c',?,'assistant','Done','hook','y')", flight)
		})
	}()
	f.r.HookWait = 2 * time.Second
	settled := f.check()
	if settled["outcome"] != "idle" || settled["changed"].(map[string]any)["turn"] != true {
		t.Fatalf("settled: %v", settled)
	}
	if f.turnStatus(flight) != "completed" || f.recon.calls != 1 {
		t.Fatalf("turn %s, reconcile passes %d", f.turnStatus(flight), f.recon.calls)
	}
	after := f.rows()
	n := 0
	for _, r := range after {
		if strings.Contains(r, " assistant Done") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("rows %v", after)
	}
	if f.check()["outcome"] != "idle" || !eqRows(f.rows(), after) {
		t.Fatal("a second check must not write")
	}
}

func TestRecheckLeavesAStopThatArrivesWhileItReadsTheScreen(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", claudeIdle)
	f.turn("in_flight", "ok", 0)
	before := f.rows()
	f.obs.AfterFirstSample = func(context.Context, string) {
		f.exec("INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at,processed_at) VALUES('h9','b','claude','http','{}','a','b')")
	}
	res := f.check()
	if res["reason"] != "hook_activity" || !eqRows(f.rows(), before) {
		t.Fatalf("%v", res)
	}
}

func TestRecheckCorrectsAStaleWorkingLampThroughReconcile(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "codex", "idle", codexIdle)
	f.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	f.recon.pass = func() { f.exec("UPDATE runs SET agent_status='idle' WHERE id='r'") }
	f.turn("queued", "pending", 0)
	before := f.rows()
	res := f.check()
	if res["outcome"] != "idle" || res["before"].(map[string]any)["agent_status"] != "working" || res["after"].(map[string]any)["agent_status"] != "idle" ||
		res["changed"].(map[string]any)["status"] != true || res["queued_scheduled"] != true {
		t.Fatalf("%v", res)
	}
	if f.queue.take("b") == 0 || f.recon.calls == 0 {
		t.Fatal("idle must schedule the queue flush after the reconcile pass")
	}
	if !eqRows(f.rows(), before) {
		t.Fatal("rows")
	}
	f.assertNoKeys()
}

func TestRecheckDoesNotWakeTheQueueWithoutIdleEvidence(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ kind, status, screen string }{
		{"codex", "blocked", codexIdle},
		{"grok", "unknown", grokIdle},
		{"agy", "blocked", agyIdle},
		{"claude", "unknown", claudeIdle},
		{"claude", "working", claudeIdle},
		{"claude", "working", claudeBusy},
	} {
		f := newFixture(t, c.kind, c.status, c.screen)
		f.turn("queued", "pending", 0)
		res := f.check()
		if res["outcome"] != "working" || f.queue.take("b") != 0 {
			t.Fatalf("%s %s: %v", c.kind, c.status, res)
		}
	}
	f := newFixture(t, "claude", "idle", claudeIdle)
	f.jobs.setKnown("r", nil)
	if res := f.check(); res["reason"] != "status_unconfirmed" {
		t.Fatalf("%v", res)
	}
	f.jobs.setKnown("r", u32(2))
	res := f.check()
	if res["outcome"] != "background" || res["background_jobs"] != float64(2) || res["background_secs"] != float64(0) || res["background_stuck"] != false {
		t.Fatalf("%v", res)
	}
	f.jobs.dur["r"] = lcaux.BackgroundDuration{Secs: 42, Stuck: true}
	res = f.check()
	if res["background_secs"] != float64(42) || res["background_stuck"] != true {
		t.Fatalf("%v", res)
	}
}

func TestRecheckRespectsAgyLiveState(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		state          string
		tasks, pending uint32
		confirm        bool
		outcome        string
	}{
		{"tool_use", 0, 0, false, "working"},
		{"idle", 2, 0, false, "background"},
		{"idle", 0, 0, true, "working"},
		{"idle", 0, 1, false, "working"},
	} {
		f := newFixture(t, "agy", "idle", agyIdle)
		f.turn("queued", "pending", 0)
		live := agybusy.LiveState{AgentState: c.state, TaskCount: c.tasks, PendingInputCount: c.pending, ToolConfirmationPending: c.confirm}
		f.agy.live["r"] = live
		res := f.check()
		if res["outcome"] != c.outcome || res["queued_scheduled"] != false {
			t.Fatalf("%+v: %v", c, res)
		}
		if got, _ := f.agy.LiveState("r"); got != live {
			t.Fatal("recheck must not touch the live state")
		}
	}
	f := newFixture(t, "agy", "idle", agyIdle)
	flight := f.turn("in_flight", "ok", 0)
	f.agy.held[flight] = true
	if res := f.check(); res["outcome"] != "working" {
		t.Fatalf("%v", res)
	}
	if !f.agy.held[flight] {
		t.Fatal("held")
	}
}

func TestRecheckKeepsTheAgyNotIdleEvidenceWhileTheStatusStaysWorking(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "agy", "working", agyIdle)
	flight := f.turn("in_flight", "ok", 0)
	f.turn("queued", "pending", 0)
	f.agy.held[flight] = true
	before := f.rows()
	for range 2 {
		if res := f.check(); res["outcome"] != "working" {
			t.Fatalf("%v", res)
		}
	}
	if !f.agy.held[flight] || !eqRows(f.rows(), before) || f.queue.take("b") != 0 {
		t.Fatal("recheck must leave the hold, the rows and the queue alone")
	}
	f.assertNoKeys()
	if !slices.Equal(f.echo.calls, []string{"local:p1", "local:p1"}) {
		t.Fatalf("agy echo restore runs on every recheck: %v", f.echo.calls)
	}
}

func TestRecheckDoesNotPinAnEarlierInterruptOnTheTurnInFlight(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "codex", "working", codexBusy)
	flight := f.turn("in_flight", "ok", 0)
	before := f.rows()
	f.check()
	armed, ok := f.pollers.id("r")
	if !ok {
		t.Fatal("poller")
	}
	f.check()
	if again, _ := f.pollers.id("r"); again != armed || f.turnStatus(flight) != "in_flight" || !eqRows(f.rows(), before) {
		t.Fatal("a second recheck must keep the poller and the turn")
	}
	f.assertNoKeys()
}

func TestRecheckLeavesAnUnprovenDeliveryWithoutAPoller(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "working", claudeBusy)
	f.turn("in_flight", "pending", 0)
	before := f.rows()
	f.check()
	if f.pollers.Has("r") || !eqRows(f.rows(), before) {
		t.Fatal("an unproven delivery gets no poller")
	}
}

func TestRecheckIgnoresTheStatusOfAnotherTerminalOnAReusedPane(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", claudeIdle)
	grok := "grok"
	f.client.set(func(p *pane) {
		p.agent = &herdr.AgentInfo{Agent: &grok, PaneID: "p1", TerminalID: strp("another-terminal"), AgentStatus: herdr.StatusWorking,
			AgentSession: []byte(`{"agent":"grok","kind":"id","value":"another-session"}`)}
	})
	f.exec("UPDATE runs SET native_session_id='session-1' WHERE id='r'")
	f.turn("queued", "pending", 0)
	before := f.rows()
	for range 2 {
		res := f.check()
		if res["reason"] != "pane_identity_unconfirmed" || res["after"].(map[string]any)["agent_status"] != "idle" {
			t.Fatalf("%v", res)
		}
	}
	if !eqRows(f.rows(), before) || f.queue.take("b") != 0 {
		t.Fatal("rows or queue")
	}
	f.assertNoKeys()
}

func TestRecheckDoesNotReleaseAnIdleOnlyPromptWhileCodexIsUnknown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ status, after string }{{"working", "idle"}, {"blocked", "idle"}, {"working", "unknown"}, {"blocked", "unknown"}} {
		f := newFixture(t, "codex", "unknown", codexIdle)
		f.exec("UPDATE runs SET agent_status=? WHERE id='r'", c.status)
		after := c.after
		f.recon.pass = func() { f.exec("UPDATE runs SET agent_status=? WHERE id='r'", after) }
		f.turn("queued", "pending", 0)
		before := f.rows()
		for range 2 {
			res := f.check()
			if res["reason"] != "status_unconfirmed" || res["after"].(map[string]any)["agent_status"] != c.after || res["queued_scheduled"] != false {
				t.Fatalf("%+v: %v", c, res)
			}
		}
		if f.queue.take("b") != 0 || !eqRows(f.rows(), before) {
			t.Fatal("queue or rows")
		}
		f.assertNoKeys()
	}
}

func TestRecheckRearmsAMissingPollerOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "working", claudeBusy)
	flight := f.turn("in_flight", "ok", 0)
	f.check()
	armed, ok := f.pollers.id("r")
	if !ok {
		t.Fatal("poller")
	}
	f.check()
	if again, _ := f.pollers.id("r"); again != armed || f.turnStatus(flight) != "in_flight" {
		t.Fatal("rearm once")
	}
	if !slices.Equal(f.pollers.calls(), []string{"r b " + flight}) {
		t.Fatalf("armed %v", f.pollers.calls())
	}
	g := newFixture(t, "claude", "working", claudeBusy)
	g.turn("in_flight", "ok", 0)
	g.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('r0','b','exited','idle','t')")
	g.recon.pass = func() { g.exec("UPDATE runs SET state='stopping' WHERE id='r'") }
	g.r.Recheck(context.Background(), "b")
	if g.pollers.Has("r") {
		t.Fatal("a run that stopped running is not rearmed")
	}
}

func TestRecheckReportsAFailedScreenReadAsUnavailable(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", claudeIdle)
	f.turn("in_flight", "ok", 0)
	before := f.rows()
	f.client.readErr = errBoom
	_, err := f.r.Recheck(context.Background(), "b")
	if !isReason(err, ports.LcUnavailable, "recheck_host_unavailable") || !eqRows(f.rows(), before) {
		t.Fatalf("%v", err)
	}
}

func TestRecheckLeavesAMissingPaneToReconcile(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", claudeIdle)
	f.client.set(func(p *pane) { p.agent = nil })
	f.recon.pass = func() { f.exec("UPDATE runs SET state='exited' WHERE id='r'") }
	res := f.check()
	if res["outcome"] != "pane_gone" {
		t.Fatalf("%v", res)
	}
	if _, ok := res["suggest"]; ok != (res["after"].(map[string]any)["state"] == "running") {
		t.Fatalf("%v", res)
	}
	g := newFixture(t, "claude", "idle", claudeIdle)
	g.client.set(func(p *pane) { p.info = nil })
	res = g.check()
	if res["outcome"] != "pane_gone" || res["suggest"] != "restart" {
		t.Fatalf("running run with a gone pane suggests restart: %v", res)
	}
}

func TestRecheckDoesNotAcceptTruncatedScreens(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "codex", "idle", codexIdle)
	f.client.set(func(p *pane) { p.screen.Truncated = true })
	res := f.check()
	if _, ok := res["screen_summary"]; res["reason"] != "incomplete_screen" || ok {
		t.Fatalf("%v", res)
	}
}

func TestRemoteRecheckCollectsTheSpoolFirstAndStopsWhenTheHostIsGone(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "codex", "idle", codexIdle)
	f.turn("in_flight", "ok", 0)
	f.exec("UPDATE projects SET host='recheck-x' WHERE id='p'")
	before := f.rows()
	f.hosts.connected = false
	if _, err := f.r.Recheck(context.Background(), "b"); !isReason(err, ports.LcUnavailable, "recheck_host_unavailable") {
		t.Fatalf("%v", err)
	}
	f.hosts.connected, f.hosts.drainErr = true, errBoom
	if _, err := f.r.Recheck(context.Background(), "b"); !isReason(err, ports.LcUnavailable, "recheck_host_unavailable") {
		t.Fatalf("%v", err)
	}
	if f.hosts.drains == 0 || !eqRows(f.rows(), before) || len(f.client.methods()) != 0 {
		t.Fatalf("drains %d methods %v", f.hosts.drains, f.client.methods())
	}
	f.hosts.drainErr = nil
	if res := f.check(); res["outcome"] != "turn_open" {
		t.Fatalf("%v", res)
	}
}

func TestRecheckStatusShowsDeadTUIAndClearsWarningAfterRecovery(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "agy", "idle", agyDead)
	f.turn("queued", "pending", 3)
	f.warnings.MarkComposerWarning("r")
	res := f.check()
	if res["outcome"] != "unreadable" || res["suggest"] != "restart" || res["screen_summary"].([]any)[2] != "^[[27u" || res["changed"].(map[string]any)["status"] != false {
		t.Fatalf("%v", res)
	}
	if !f.warnings.ComposerWarning("r") {
		t.Fatal("the warning stays while the TUI is dead")
	}
	for _, r := range f.rows() {
		if strings.Contains(r, "^[[27u") {
			t.Fatalf("the dead screen must not reach messages: %v", r)
		}
	}
	f.client.set(func(p *pane) { p.screen.Text = agyIdle })
	res = f.check()
	if res["outcome"] != "idle" || res["changed"].(map[string]any)["composer_warning"] != true || f.warnings.ComposerWarning("r") {
		t.Fatalf("%v", res)
	}
	if !slices.Equal(f.emits.bots, []string{"b"}) {
		t.Fatalf("emits %v", f.emits.bots)
	}
	f.warnings.MarkComposerWarning("r")
	delivered := f.turn("in_flight", "pending", 0)
	f.warnings.ClearAfterDelivery(context.Background(), f.store, f.emits, delivered)
	if f.warnings.ComposerWarning("r") {
		t.Fatal("a delivery clears the warning")
	}
	f.assertNoKeys()
}

func TestRecheckStatusReportsDraftsAndPermissionsWithoutChanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", "──────\n❯ draft\n──────\n")
	draft := f.check()
	if draft["outcome"] != "draft" || draft["changed"].(map[string]any)["status"] != false {
		t.Fatalf("%v", draft)
	}
	f.client.set(func(p *pane) {
		p.screen.Text = "────────────────────────────────\n Bash command\n echo fixture\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n Esc to cancel\n"
	})
	blocked := f.check()
	if blocked["outcome"] != "blocked" || blocked["after"].(map[string]any)["agent_status"] != "idle" {
		t.Fatalf("%v", blocked)
	}
	f.assertNoKeys()
}

func TestRecheckStatusRejectsAPIBotsInactiveRunsAndParallelCalls(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", claudeIdle)
	guard, err := f.locks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Recheck(context.Background(), "b"); !isReason(err, ports.LcConflict, "recheck_busy") {
		t.Fatalf("held lock: %v", err)
	}
	guard.Unlock()
	f.r.claim("b")
	if _, err := f.r.Recheck(context.Background(), "b"); !isReason(err, ports.LcConflict, "recheck_busy") {
		t.Fatalf("parallel recheck: %v", err)
	}
	f.r.release("b")
	f.exec("UPDATE runs SET state='starting' WHERE id='r'")
	_, err = f.r.Recheck(context.Background(), "b")
	if !isReason(err, ports.LcConflict, "run_not_running") || err.(*ports.LcError).Body["state"] != "starting" {
		t.Fatalf("starting: %v", err)
	}
	f.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	if _, err := f.r.Recheck(context.Background(), "b"); !isReason(err, ports.LcConflict, "no_active_run") {
		t.Fatalf("stopped: %v", err)
	}
	f.exec("UPDATE projects SET handed_off_to='mac' WHERE id='p'")
	_, err = f.r.Recheck(context.Background(), "b")
	if !isReason(err, ports.LcConflict, "handed_off") || err.(*ports.LcError).Body["handed_off_to"] != "mac" {
		t.Fatalf("handed off: %v", err)
	}
	f.exec("UPDATE bots SET kind='claude-api' WHERE id='b'")
	if _, err := f.r.Recheck(context.Background(), "b"); !isReason(err, ports.LcUnprocessable, "recheck_requires_terminal") {
		t.Fatalf("api: %v", err)
	}
	f.exec("UPDATE bots SET deleted_at='x' WHERE id='b'")
	if _, err := f.r.Recheck(context.Background(), "b"); !isKindMsg(err, ports.LcNotFound, "bot") {
		t.Fatalf("deleted: %v", err)
	}
	if _, err := f.r.Recheck(context.Background(), "missing"); !isKindMsg(err, ports.LcNotFound, "bot") {
		t.Fatalf("missing: %v", err)
	}
	if len(f.client.methods()) != 0 {
		t.Fatalf("methods %v", f.client.methods())
	}
}

func TestRecheckStatusDoesNotReadAPaneWithMissingIdentity(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", claudeIdle)
	f.client.set(func(p *pane) { p.agent.TerminalID = nil })
	res := f.check()
	if _, ok := res["screen_summary"]; res["outcome"] == "idle" || ok || slices.Contains(f.client.methods(), "pane.read") {
		t.Fatalf("%v %v", res, f.client.methods())
	}
}

func TestRecheckReportsATargetThatChangedWhileItLooked(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", claudeIdle)
	f.recon.pass = func() {
		f.exec("UPDATE runs SET state='exited' WHERE id='r'")
		f.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('r2','b','running','idle','t')")
	}
	if _, err := f.r.Recheck(context.Background(), "b"); !isReason(err, ports.LcConflict, "recheck_target_changed") {
		t.Fatalf("%v", err)
	}
	g := newFixture(t, "claude", "idle", claudeIdle)
	g.r.LockWait = 20 * time.Millisecond
	var held ports.BotLockGuard
	g.recon.pass = func() { held, _ = g.locks.LockBot(context.Background(), "b") }
	if _, err := g.r.Recheck(context.Background(), "b"); !isReason(err, ports.LcConflict, "recheck_busy") {
		t.Fatalf("lock wait: %v", err)
	}
	held.Unlock()
	if g.r.claim("b") {
		g.r.release("b")
	} else {
		t.Fatal("the claim must be released after an error")
	}
}

func TestRecheckDoesNotWaitForASlowReconcilePass(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "idle", claudeIdle)
	f.r.ReconcileWait = 20 * time.Millisecond
	release := make(chan struct{})
	f.recon.pass = func() { <-release }
	f.recon.err = errBoom
	start := time.Now()
	res := f.check()
	close(release)
	if res["outcome"] != "idle" || time.Since(start) > 5*time.Second {
		t.Fatalf("%v", res)
	}
}

func TestRecheckRunnerSQLIsTheRustSQLVerbatim(t *testing.T) {
	t.Parallel()
	runner, err := os.ReadFile("../../../../daemon/src/runners/recheck_status.rs")
	if err != nil {
		t.Fatal(err)
	}
	handoff, err := os.ReadFile("../../../../crates/am-lifecycle/src/handoff.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runner), `"`+sqlQueuedForBot+`"`) || !strings.Contains(string(handoff), `"`+sqlBotHandedOff+`"`) {
		t.Fatal("SQL drifted")
	}
	for _, c := range []string{"Duration::from_secs(5) }", "const RECONCILE_WAIT: Duration = Duration::from_secs(10);", "const LOCK_WAIT: Duration = Duration::from_secs(5);",
		"const TICK: Duration = Duration::from_millis(100);", `"recheck_busy", json!({"retryable":true})`, `json!({"error":"recheck_requires_terminal"})`,
		`LcError::conflict("no_active_run", json!({}))`, `LcError::conflict("run_not_running", json!({"state":run.state}))`, `then_some("restart")`} {
		if !strings.Contains(string(runner), c) {
			t.Errorf("recheck_status.rs drifted: %s", c)
		}
	}
	if HookWait != 5*time.Second || ReconcileWait != 10*time.Second || LockWait != 5*time.Second || Tick != 100*time.Millisecond || DrainBudget != 4*time.Second {
		t.Fatal("constants")
	}
}

func TestRecheckRearmsOnlyTheRunAndTurnItStartedWith(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "claude", "working", claudeBusy)
	f.turn("in_flight", "ok", 0)
	f.recon.pass = func() {
		f.exec("UPDATE runs SET state='exited' WHERE id='r'")
		f.exec("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,terminal_id,started_at) VALUES('r2','b','running','working','p1','terminal-r','t')")
	}
	if _, err := f.r.Recheck(context.Background(), "b"); !isReason(err, ports.LcConflict, "recheck_target_changed") {
		t.Fatalf("%v", err)
	}
	if len(f.pollers.calls()) != 0 || f.pollers.Has("r") || f.pollers.Has("r2") {
		t.Fatalf("another run took over, nothing is armed: %v", f.pollers.calls())
	}

	g := newFixture(t, "claude", "working", claudeBusy)
	first := g.turn("in_flight", "ok", 0)
	g.recon.pass = func() {
		g.exec("UPDATE turns SET status='completed', completed_at='y' WHERE id=?", first)
		g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('next','c','r','web','in_flight','ok','2026-12-10T00:00:09.000Z')")
	}
	res := g.check()
	if res["turn_id"] != "next" || res["changed"].(map[string]any)["turn"] != true {
		t.Fatalf("%v", res)
	}
	if len(g.pollers.calls()) != 0 {
		t.Fatalf("the turn it started with is over, the next one is not armed here: %v", g.pollers.calls())
	}

	h := newFixture(t, "claude", "working", claudeBusy)
	gone := h.turn("in_flight", "ok", 0)
	h.recon.pass = func() { h.exec("UPDATE turns SET status='completed', completed_at='y' WHERE id=?", gone) }
	h.check()
	if len(h.pollers.calls()) != 0 {
		t.Fatalf("no turn in flight, nothing is armed: %v", h.pollers.calls())
	}

	k := newFixture(t, "claude", "working", claudeBusy)
	k.check()
	if len(k.pollers.calls()) != 0 {
		t.Fatalf("without a turn nothing is armed: %v", k.pollers.calls())
	}
}

func TestRecheckDoesNotReleaseTheQueueWhenATurnStartsWhileItLooks(t *testing.T) {
	t.Parallel()
	for kind, screen := range map[string]string{"claude": claudeIdle, "codex": codexIdle, "grok": grokIdle, "agy": agyIdle} {
		f := newFixture(t, kind, "idle", screen)
		f.turn("queued", "pending", 0)
		f.warnings.MarkComposerWarning("r")
		started := ""
		f.obs.AfterFirstSample = func(context.Context, string) { started = f.turn("in_flight", "ok", 0) }
		res := f.check()
		if started == "" || res["outcome"] != "working" || res["reason"] != "status_unconfirmed" || res["turn_id"] != started || res["queued_scheduled"] != false {
			t.Fatalf("%s: %v", kind, res)
		}
		changed := res["changed"].(map[string]any)
		if changed["turn"] != false || changed["composer_warning"] != false {
			t.Fatalf("%s: there was no turn before, so none changed: %v", kind, res)
		}
		if f.queue.take("b") != 0 || !f.warnings.ComposerWarning("r") || len(f.emits.bots) != 0 {
			t.Fatalf("%s: a turn in flight must keep the queue and the warning", kind)
		}
		f.obs.AfterFirstSample = nil
		f.exec("UPDATE turns SET status='completed', completed_at='y' WHERE id=?", started)
		res = f.check()
		if res["outcome"] != "idle" || res["changed"].(map[string]any)["composer_warning"] != true || res["queued_scheduled"] != true || f.queue.take("b") != 1 {
			t.Fatalf("%s: once the turn is over the queue is released: %v", kind, res)
		}
	}
}

func TestRecheckDoesNotReleaseTheQueueWhileTheStoredStatusIsNotIdle(t *testing.T) {
	t.Parallel()
	for _, stored := range []string{"working", "blocked", "unknown"} {
		f := newFixture(t, "codex", "idle", codexIdle)
		f.exec("UPDATE runs SET agent_status=? WHERE id='r'", stored)
		f.turn("queued", "pending", 0)
		res := f.check()
		if res["outcome"] != "working" || res["reason"] != "status_unconfirmed" || res["queued_scheduled"] != false || f.queue.take("b") != 0 {
			t.Fatalf("%q: %v", stored, res)
		}
	}
}

func TestRecheckRestoresTheAgyEchoOnlyForAgyBotsWithAPane(t *testing.T) {
	t.Parallel()
	for kind, screen := range map[string]string{"claude": claudeIdle, "codex": codexIdle, "grok": grokIdle} {
		f := newFixture(t, kind, "idle", screen)
		if res := f.check(); res["outcome"] != "idle" || len(f.echo.seen()) != 0 {
			t.Fatalf("%s: %v, echo %v", kind, res, f.echo.seen())
		}
	}
	for _, pane := range []string{"NULL", "''", "'  '"} {
		f := newFixture(t, "agy", "idle", agyIdle)
		f.exec("UPDATE runs SET pane_id=" + pane + " WHERE id='r'")
		f.check()
		if len(f.echo.seen()) != 0 {
			t.Fatalf("pane %s: echo %v", pane, f.echo.seen())
		}
	}
	f := newFixture(t, "agy", "idle", agyIdle)
	if res := f.check(); res["outcome"] != "idle" || !slices.Equal(f.echo.seen(), []string{"local:p1"}) {
		t.Fatalf("%v, echo %v", res, f.echo.seen())
	}
	f = newFixture(t, "agy", "idle", agyIdle)
	f.exec("UPDATE projects SET host='recheck-x' WHERE id='p'")
	if res := f.check(); res["outcome"] != "idle" || !slices.Equal(f.echo.seen(), []string{"recheck-x:p1"}) {
		t.Fatalf("%v, echo %v", res, f.echo.seen())
	}
	f = newFixture(t, "agy", "idle", agyIdle)
	f.stopHook()
	if res := f.check(); res["reason"] != "hook_activity" || !slices.Equal(f.echo.seen(), []string{"local:p1"}) {
		t.Fatalf("the echo is restored even while hooks are unsettled: %v, echo %v", res, f.echo.seen())
	}
}
