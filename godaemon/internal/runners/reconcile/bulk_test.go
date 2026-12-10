package reconcile

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	claudeNotice    = "Update installed · Restart to update"
	codexInstalled  = "codex 有新版 0.157.0（這個 run 跑的是 0.155.1），已安裝，重啟套用"
	codexNeedsSetup = "codex 有新版 0.157.0（這個 run 跑的是 0.155.1），需安裝"
)

type gates struct {
	mu     sync.Mutex
	before map[string]func()
	after  map[string]func()
}

func (g *gates) run(m map[string]func(), bot string) {
	g.mu.Lock()
	fn := m[bot]
	delete(m, bot)
	g.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (g *gates) armBefore(bot string, fn func()) {
	g.mu.Lock()
	g.before[bot] = fn
	g.mu.Unlock()
}

func (g *gates) armAfter(bot string, fn func()) {
	g.mu.Lock()
	g.after[bot] = fn
	g.mu.Unlock()
}

func (g *gates) hold(bot string) chan struct{} {
	release := make(chan struct{})
	g.armBefore(bot, func() { <-release })
	return release
}

type bulkEnv struct {
	*env
	b      *Bulk
	lc     *fakeLifecycle
	jobs   *fakeJobs
	hosts  *fakeHosts
	events *recorder
	gates  *gates
}

func newBulkEnv(t *testing.T) *bulkEnv {
	t.Helper()
	e := newEnv(t)
	e.exec("INSERT INTO supervisors (id, created_at, updated_at) VALUES (?, ?, ?)", supervisorinbox.SupervisorID, "2026-01-01T00:00:00.000Z", "2026-01-01T00:00:00.000Z")
	be := &bulkEnv{env: e, lc: newLifecycle(e), jobs: newJobs(), hosts: newHosts(), events: newRecorder(),
		gates: &gates{before: map[string]func(){}, after: map[string]func(){}}}
	be.lc.jobs = be.jobs
	b, err := NewBulk(BulkDeps{Store: e.store, Lifecycle: be.lc, Jobs: be.jobs, Events: be.events, Hosts: be.hosts, SupervisorLock: &supLock{}})
	if err != nil {
		t.Fatal(err)
	}
	b.hooks = bulkHooks{
		beforeLookup: func(bot string) { be.gates.run(be.gates.before, bot) },
		afterLookup:  func(bot string) { be.gates.run(be.gates.after, bot) },
	}
	t.Cleanup(b.Close)
	be.b = b
	return be
}

func rows(v any) []map[string]any {
	out := []map[string]any{}
	switch x := v.(type) {
	case []any:
		for _, r := range x {
			out = append(out, r.(map[string]any))
		}
	}
	return out
}

func hasBot(v any, bot string) bool {
	for _, r := range rows(v) {
		if r["bot_id"] == bot {
			return true
		}
	}
	return false
}

func rowFor(v any, bot string) map[string]any {
	for _, r := range rows(v) {
		if r["bot_id"] == bot {
			return r
		}
	}
	return nil
}

func doneFor(id any) func(event) bool {
	return func(ev event) bool { return ev.kind == "bots_restart_done" && ev.data["batch_id"] == id }
}

func (be *bulkEnv) spawn() map[string]any {
	be.t.Helper()
	plan, err := be.b.Spawn(context.Background())
	if err != nil {
		be.t.Fatal(err)
	}
	return plan
}

func (be *bulkEnv) spawnScoped(kind, host string) map[string]any {
	be.t.Helper()
	plan, err := be.b.SpawnScoped(context.Background(), &Scope{Kind: kind, Host: host})
	if err != nil {
		be.t.Fatal(err)
	}
	return plan
}

func (be *bulkEnv) waitIdle() {
	be.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, busy := be.b.RunningBatch(); !busy {
			return
		}
		if time.Now().After(deadline) {
			be.t.Fatal("batch slot never freed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestThePlanSkipsABotWhosePaneStillHasBackgroundWork(t *testing.T) {
	be := newBulkEnv(t)
	busy, _ := be.pending("bg", "claude", claudeNotice)
	fresh, _ := be.pending("fresh", "claude", claudeNotice)
	be.jobs.setScreen("pane-"+busy, 1)
	plan := be.spawn()
	row := rowFor(plan["skipped"], busy)
	if row == nil || row["reason"] != "background_jobs" || row["reason_label"] != "背景執行中（1）" {
		t.Fatalf("%v", plan)
	}
	if !hasBot(plan["planned"], fresh) || hasBot(plan["planned"], busy) {
		t.Fatalf("%v", plan)
	}
	be.events.waitFor(t, "done", doneFor(plan["batch_id"]))
}

func TestBackgroundWorkThatStartsAfterThePlanIsCaughtAtRestartTime(t *testing.T) {
	be := newBulkEnv(t)
	first, _ := be.pending("first", "claude", claudeNotice)
	late, lateRun := be.pending("late", "claude", claudeNotice)
	release := be.gates.hold(first)
	plan := be.spawn()
	if !hasBot(plan["planned"], late) {
		t.Fatalf("clean at plan time: %v", plan)
	}
	be.jobs.setScreen("pane-"+late, 1)
	close(release)
	be.events.waitFor(t, "done", doneFor(plan["batch_id"]))
	skip, ok := be.events.find(func(ev event) bool {
		return ev.kind == "bots_restart_progress" && ev.data["bot_id"] == late && ev.data["status"] == "skipped"
	})
	if !ok || skip.data["reason"] != "background_jobs" || skip.data["reason_label"] != "背景執行中（1）" {
		t.Fatalf("%+v", be.events.snapshot())
	}
	if _, touched := be.events.find(func(ev event) bool {
		return ev.kind == "bots_restart_progress" && ev.data["bot_id"] == late && ev.data["status"] == "restarting"
	}); touched {
		t.Fatal("late bot must not be touched")
	}
	if be.activeRunID(late) != lateRun {
		t.Fatal("its run was replaced")
	}
}

func TestAFreshHookReportAfterRecheckStillSkipsTheBulkRestart(t *testing.T) {
	be := newBulkEnv(t)
	bot, run := be.pending("late-hook", "claude", claudeNotice)
	be.lc.restartErr[bot] = ports.NewLcConflict("not_idle", map[string]any{"bot_id": bot, "busy": "background_jobs:1"})
	res := be.b.restartResuming(context.Background(), bot, nil)
	if res.busy != SkipBackgroundJobs(1) {
		t.Fatalf("new background work is a skip: %+v", res)
	}
	if be.activeRunID(bot) != run {
		t.Fatal("the bot run stays live")
	}
}

func TestBackgroundWorkThatStartsAfterTheFinalRecheckIsCaughtUnderTheBotLock(t *testing.T) {
	be := newBulkEnv(t)
	bot, run := be.pending("late-after-recheck", "claude", claudeNotice)
	be.jobs.setScreen("pane-"+bot, 0)
	be.gates.armBefore(bot, func() { be.jobs.setScreen("pane-"+bot, 1) })
	plan := be.spawn()
	if !hasBot(plan["planned"], bot) {
		t.Fatalf("initial read is clean: %v", plan)
	}
	be.events.waitFor(t, "done", doneFor(plan["batch_id"]))
	skip, ok := be.events.find(func(ev event) bool {
		return ev.kind == "bots_restart_progress" && ev.data["bot_id"] == bot && ev.data["status"] == "skipped"
	})
	if !ok || skip.data["reason"] != "background_jobs" {
		t.Fatalf("%+v", be.events.snapshot())
	}
	if be.activeRunID(bot) != run {
		t.Fatal("the run with the new background shell is untouched")
	}
}

func TestAStaleOrMissingBackgroundCountIsRefreshedFromTheScreenBeforeDeciding(t *testing.T) {
	be := newBulkEnv(t)
	stale, staleRun := be.pending("stale", "claude", claudeNotice)
	unseen, _ := be.pending("unseen", "claude", claudeNotice)
	clean, cleanRun := be.pending("clean", "claude", claudeNotice)
	be.jobs.record(staleRun, 0)
	be.jobs.record(cleanRun, 0)
	be.jobs.setScreen("pane-"+stale, 1)
	be.jobs.setScreen("pane-"+unseen, 1)
	be.jobs.setScreen("pane-"+clean, 0)
	plan := be.spawn()
	reason := func(id string) any {
		if r := rowFor(plan["skipped"], id); r != nil {
			return r["reason"]
		}
		return nil
	}
	if reason(stale) != "background_jobs" || reason(unseen) != "background_jobs" || reason(clean) != nil || !hasBot(plan["planned"], clean) {
		t.Fatalf("%v", plan)
	}
	be.events.waitFor(t, "done", doneFor(plan["batch_id"]))
}

func TestAFailedRestartLeavesNoDeadRunAndTellsTheSupervisor(t *testing.T) {
	be := newBulkEnv(t)
	bot, run := be.pending("alfa", "claude", claudeNotice)
	be.lc.restartErr[bot] = &ports.LcError{Kind: ports.LcBad, Message: "identity is not known"}
	be.lc.dead[run] = true
	be.b.runBatch(context.Background(), "batch-1", []Target{{BotID: bot, Name: "alfa"}}, nil, nil, nil)
	if be.activeRunID(bot) != "" {
		t.Fatal("no run is left behind for a bot that did not come back")
	}
	got := be.strings("SELECT bot_id FROM supervisor_inbox WHERE kind='bot_restart_failed'")
	if len(got) != 1 || got[0] != bot {
		t.Fatalf("the supervisor is told: %v", got)
	}
	if key := be.scalar("SELECT event_key FROM supervisor_inbox WHERE kind='bot_restart_failed'"); key != "bot_restart_failed:batch-1:"+bot {
		t.Fatal(key)
	}
}

func TestABotThatGotBusyAfterThePlanIsSkippedNotRestarted(t *testing.T) {
	be := newBulkEnv(t)
	bot := be.bot("alfa", "claude", "p-local")
	run := be.run(bot, "running", "working")
	be.exec("UPDATE runs SET update_notice=? WHERE id=?", claudeNotice, run)
	be.b.runBatch(context.Background(), "batch-busy", []Target{{BotID: bot, Name: "alfa"}}, nil, nil, nil)
	if be.activeRunID(bot) != run || be.lc.restartCount(bot) != 0 {
		t.Fatal("a bot mid-turn must not be restarted")
	}
	done := be.events.waitFor(t, "done", doneFor("batch-busy"))
	if len(rows(done.data["ok"])) != 0 || rows(done.data["skipped"])[0]["reason"] != "working" {
		t.Fatalf("%v", done.data)
	}
	if w, ok := be.b.recheck(context.Background(), bot); !ok || w != SkipWorking {
		t.Fatal(w)
	}
	be.exec("UPDATE runs SET update_notice=NULL, agent_status='idle' WHERE bot_id=?", bot)
	if w, ok := be.b.recheck(context.Background(), bot); !ok || w != SkipNoLongerPending {
		t.Fatal(w)
	}
}

func TestAScopedBatchOnlySeesThatKindOnThatHost(t *testing.T) {
	be := newBulkEnv(t)
	be.pending("cx", "codex", codexInstalled)
	be.pending("cl", "claude", claudeNotice)
	far, _ := be.pending("cx-far", "codex", codexInstalled)
	be.exec("UPDATE bots SET project_id='p-far' WHERE id=?", far)
	cands, err := be.b.Candidates(context.Background(), &Scope{Kind: "codex", Host: "local"})
	if err != nil || len(cands) != 1 || cands[0].Name != "cx" {
		t.Fatalf("%v %v", names(cands), err)
	}
	all, err := be.b.Candidates(context.Background(), nil)
	if err != nil || len(all) != 3 {
		t.Fatalf("%v %v", names(all), err)
	}
	plan := be.spawnScoped("codex", "nowhere")
	if plan["total"] != 0 {
		t.Fatalf("%v", plan)
	}
}

func TestADeferredScopedRestartDoesNotFollowARepointedHost(t *testing.T) {
	be := newBulkEnv(t)
	host := "restart-repoint"
	be.hosts.set(host, 1)
	fenceA := ports.HostFence{HostID: host, Generation: 1, Ticket: 1}
	be.exec("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-repoint', '/repoint', 'repoint', ?, ?)", host, "2026-01-01T00:00:00.000Z")
	bot, run := be.pending("codex-on-b", "codex", "codex update installed; restart to apply")
	be.exec("UPDATE bots SET project_id='p-repoint' WHERE id=?", bot)
	be.b.mu.Lock()
	be.b.running = &running{batchID: "batch-before-repoint", remaining: map[string]struct{}{}}
	be.b.mu.Unlock()
	queued, err := be.b.SpawnScopedFenced(context.Background(), Scope{Kind: "codex", Host: host}, fenceA)
	if err != nil || queued["restart_status"] != "deferred" {
		t.Fatalf("%v %v", queued, err)
	}
	be.hosts.set(host, 2)
	be.b.mu.Lock()
	followups := be.b.running.followups
	be.b.running = nil
	be.b.mu.Unlock()
	if len(followups) != 1 || followups[0].scope != (Scope{Kind: "codex", Host: host}) || followups[0].fence == nil || !followups[0].fence.SameAuthority(fenceA) {
		t.Fatalf("%+v", followups)
	}
	be.b.runFollowups(context.Background(), followups)
	if id, busy := be.b.RunningBatch(); busy {
		t.Fatalf("stale fence opened %s", id)
	}
	if be.activeRunID(bot) != run || be.lc.restartCount(bot) != 0 {
		t.Fatal("B's bot must not be restarted by A's deferred request")
	}
}

func TestASecondBatchWhileOneIsRunningJoinsTheFirst(t *testing.T) {
	be := newBulkEnv(t)
	be.b.mu.Lock()
	be.b.running = &running{batchID: "batch-first", remaining: map[string]struct{}{}}
	be.b.mu.Unlock()
	second := be.spawn()
	if second["batch_id"] != "batch-first" || second["already_running"] != true || second["total"] != 0 {
		t.Fatalf("%v", second)
	}
	be.b.release()
	if _, busy := be.b.RunningBatch(); busy {
		t.Fatal("release frees the slot")
	}
	third := be.spawn()
	if third["batch_id"] == "batch-first" || third["already_running"] != nil {
		t.Fatalf("%v", third)
	}
	if _, busy := be.b.RunningBatch(); busy {
		t.Fatal("an empty batch does not hold the slot")
	}
}

func (be *bulkEnv) firstBotReadFails(bot string) {
	be.gates.armBefore(bot, func() { be.hide("bots") })
	be.gates.armAfter(bot, func() { be.unhide("bots") })
}

func (be *bulkEnv) child(name string) (string, string) {
	parent := be.bot(name+"-parent", "claude", "p-local")
	kid := be.bot(name, "claude", "p-local")
	be.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", parent, kid)
	run := be.run(kid, "running", "idle")
	return kid, run
}

func TestAChildWhoseBotRowCannotBeReadFailsInsteadOfBeingRestartedAsARegularBot(t *testing.T) {
	be := newBulkEnv(t)
	kid, run := be.child("ui")
	be.firstBotReadFails(kid)
	res := be.b.restartResuming(context.Background(), kid, nil)
	if res.err == nil || !strings.Contains(res.err.Error(), "讀不到 bot 的類別") || res.busy.Valid() {
		t.Fatalf("%+v", res)
	}
	if be.lc.restartCount(kid) != 0 || be.activeRunID(kid) != run {
		t.Fatal("child untouched")
	}
	if res := be.b.restartResuming(context.Background(), kid, nil); res.busy != SkipChild {
		t.Fatalf("%+v", res)
	}
}

func TestTheRestartPathFollowsTheBotKind(t *testing.T) {
	be := newBulkEnv(t)
	kid, run := be.child("ui")
	if res := be.b.restartResuming(context.Background(), kid, nil); res.busy != SkipChild {
		t.Fatalf("%+v", res)
	}
	if be.lc.restartCount(kid) != 0 || be.activeRunID(kid) != run {
		t.Fatal("child untouched")
	}
	bot, _ := be.pending("alfa", "claude", claudeNotice)
	be.lc.restartErr[bot] = &ports.LcError{Kind: ports.LcBad, Message: "identity is not known on this host"}
	res := be.b.restartResuming(context.Background(), bot, nil)
	if res.err == nil || !strings.Contains(res.err.Error(), "identity is not known") {
		t.Fatalf("%+v", res)
	}
	be.lc.mu.Lock()
	opts := be.lc.restarts[len(be.lc.restarts)-1].opts
	be.lc.mu.Unlock()
	if !opts.ResumeNative || !opts.RequireIdle || !opts.RefuseBackgroundJobs {
		t.Fatalf("%+v", opts)
	}
	if res := be.b.restartResuming(context.Background(), "no-such-bot", nil); res.busy != SkipNoLongerPending {
		t.Fatalf("%+v", res)
	}
}

func TestSpawnReportsAChildAsSkipped(t *testing.T) {
	be := newBulkEnv(t)
	kid, run := be.child("rh")
	be.exec("UPDATE bots SET managed_by='user' WHERE id=?", kid)
	be.exec("UPDATE runs SET update_notice=? WHERE id=?", claudeNotice, run)
	result := be.spawn()
	skipped := rows(result["skipped"])
	if result["total"] != 0 || len(rows(result["planned"])) != 0 || len(skipped) != 1 || skipped[0]["bot_id"] != kid || skipped[0]["reason"] != "child" ||
		!strings.Contains(skipped[0]["reason_label"].(string), "父 bot") {
		t.Fatalf("%v", result)
	}
	done := be.events.waitFor(t, "done", doneFor(result["batch_id"]))
	if rows(done.data["skipped"])[0]["bot_id"] != kid {
		t.Fatalf("%v", done.data)
	}
}

func TestOneUnclassifiableBotDoesNotStopTheBatch(t *testing.T) {
	be := newBulkEnv(t)
	kid, kidRun := be.child("ui")
	be.exec("UPDATE runs SET update_notice=? WHERE id=?", claudeNotice, kidRun)
	other, _ := be.pending("alfa", "claude", claudeNotice)
	be.lc.restartErr[other] = &ports.LcError{Kind: ports.LcBad, Message: "identity is not known"}
	be.firstBotReadFails(kid)
	be.b.runBatch(context.Background(), "batch-lookup", []Target{{BotID: kid, Name: "ui"}, {BotID: other, Name: "alfa"}}, nil, nil, nil)
	done := be.events.waitFor(t, "done", doneFor("batch-lookup"))
	failed, skipped := rows(done.data["failed"]), rows(done.data["skipped"])
	if len(failed) != 1 || failed[0]["bot_id"] != other {
		t.Fatalf("%v", done.data)
	}
	if len(skipped) != 1 || skipped[0]["bot_id"] != kid || (skipped[0]["reason"] != "state_unreadable" && skipped[0]["reason"] != "child") {
		t.Fatalf("%v", done.data)
	}
	if len(rows(done.data["ok"])) != 0 || be.lc.restartCount(kid) != 0 || be.activeRunID(kid) != kidRun {
		t.Fatalf("%v", done.data)
	}
}

func TestABotWhoseStateCannotBeReadAtRestartTimeIsSkippedAsUnreadable(t *testing.T) {
	be := newBulkEnv(t)
	bot, run := be.pending("alfa", "claude", claudeNotice)
	if _, skip := be.b.recheck(context.Background(), bot); skip {
		t.Fatal("readable candidate can restart")
	}
	for _, table := range []string{"runs", "bots", "turns"} {
		be.hide(table)
		w, skip := be.b.recheck(context.Background(), bot)
		be.unhide(table)
		if !skip || w != SkipStateUnreadable {
			t.Fatalf("%s: %v", table, w)
		}
	}
	be.hide("runs")
	be.b.runBatch(context.Background(), "batch-unreadable", []Target{{BotID: bot, Name: "alfa"}}, nil, nil, nil)
	be.unhide("runs")
	if be.activeRunID(bot) != run {
		t.Fatal("untouched")
	}
	done := be.events.waitFor(t, "done", doneFor("batch-unreadable"))
	if rows(done.data["skipped"])[0]["reason"] != "state_unreadable" || len(rows(done.data["ok"])) != 0 || len(rows(done.data["failed"])) != 0 {
		t.Fatalf("%v", done.data)
	}
}

func TestABatchDoesNotStartWhenTheSupervisorCannotBeIdentified(t *testing.T) {
	be := newBulkEnv(t)
	be.hide("supervisors")
	if _, err := be.b.Spawn(context.Background()); err == nil {
		t.Fatal("unreadable supervisors must not mean no supervisor")
	}
	if _, busy := be.b.RunningBatch(); busy {
		t.Fatal("a batch that did not start must not hold the slot")
	}
	be.unhide("supervisors")
	if plan := be.spawn(); plan["total"] != 0 {
		t.Fatalf("%v", plan)
	}
}

func (be *bulkEnv) supervisorFixture(name string) string {
	bot := be.bot(name, "claude", "p-local")
	be.exec("UPDATE supervisors SET bot_id=?, desired_running=1 WHERE id=?", bot, supervisorinbox.SupervisorID)
	return bot
}

func (be *bulkEnv) fastVerifier(window, poll time.Duration) {
	be.b.window, be.b.poll = window, poll
}

func TestAUserStopDuringTheWaitIsNotUndoneByTheVerifier(t *testing.T) {
	be := newBulkEnv(t)
	bot := be.supervisorFixture("agm-a")
	be.fastVerifier(400*time.Millisecond, 50*time.Millisecond)
	done := make(chan struct{})
	go func() {
		be.b.verifySupervisorBack(context.Background(), bot, "agm-a", "batch-1")
		close(done)
	}()
	time.Sleep(120 * time.Millisecond)
	be.exec("UPDATE supervisors SET desired_running=0 WHERE id=?", supervisorinbox.SupervisorID)
	<-done
	if be.lc.startCount() != 0 || be.activeRunID(bot) != "" {
		t.Fatal("an explicit user stop must not be undone")
	}
}

func TestAVerifierForABotThatIsNoLongerTheSupervisorDoesNothing(t *testing.T) {
	be := newBulkEnv(t)
	bot := be.supervisorFixture("agm-b")
	other := be.bot("agm-other", "claude", "p-local")
	be.fastVerifier(400*time.Millisecond, 50*time.Millisecond)
	done := make(chan struct{})
	go func() {
		be.b.verifySupervisorBack(context.Background(), bot, "agm-b", "batch-2")
		close(done)
	}()
	time.Sleep(120 * time.Millisecond)
	be.exec("UPDATE supervisors SET bot_id=? WHERE id=?", other, supervisorinbox.SupervisorID)
	<-done
	if be.lc.startCount() != 0 {
		t.Fatal("a former supervisor must not be started")
	}
}

func TestAnUnchangedIntentStillGetsItsOneRetry(t *testing.T) {
	be := newBulkEnv(t)
	bot := be.supervisorFixture("agm-c")
	be.fastVerifier(200*time.Millisecond, 50*time.Millisecond)
	be.b.verifySupervisorBack(context.Background(), bot, "agm-c", "batch-3")
	if be.lc.startCount() != 1 {
		t.Fatal(be.lc.startCount())
	}
	if ok := be.scalar("SELECT json_extract(payload_json, '$.ok') FROM supervisor_inbox WHERE event_key='supervisor_restart_retry:batch-3'"); ok != int64(1) {
		t.Fatal(ok)
	}
}

func TestTheVerifierStopsWhenTheRunnerCloses(t *testing.T) {
	be := newBulkEnv(t)
	bot := be.supervisorFixture("agm-d")
	be.fastVerifier(time.Hour, time.Hour)
	if !be.b.tasks.spawn(func(ctx context.Context) { be.b.verifySupervisorBack(ctx, bot, "agm-d", "batch-4") }) {
		t.Fatal("spawn refused")
	}
	closed := make(chan struct{})
	go func() {
		be.b.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not join the verifier")
	}
	if be.lc.startCount() != 0 {
		t.Fatal("a cancelled verifier must not start anything")
	}
	if _, err := be.b.Spawn(context.Background()); !errors.Is(err, ErrNotReady) && err != nil {
		t.Fatal(err)
	}
}

func TestAScopedRestartBehindAnUnrelatedBatchIsDeferredAndRunsAfterIt(t *testing.T) {
	be := newBulkEnv(t)
	cl, _ := be.pending("cl", "claude", claudeNotice)
	cx, cxRun := be.pending("cx", "codex", codexNeedsSetup)
	release := be.gates.hold(cl)
	first := be.spawn()
	if len(rows(first["planned"])) != 1 {
		t.Fatalf("%v", first)
	}
	be.exec("UPDATE runs SET update_notice=? WHERE id=?", codexInstalled, cxRun)
	scoped := be.spawnScoped("codex", "local")
	if scoped["restart_status"] != "deferred" || scoped["behind_batch_id"] != first["batch_id"] || scoped["batch_id"] == first["batch_id"] {
		t.Fatalf("%v", scoped)
	}
	if _, touched := be.events.find(func(ev event) bool { return ev.kind == "bots_restart_progress" && ev.data["bot_id"] == cx }); touched {
		t.Fatal("codex must wait")
	}
	close(release)
	be.events.waitFor(t, "codex follow-up", func(ev event) bool {
		return ev.kind == "bots_restart_progress" && ev.data["bot_id"] == cx && ev.data["batch_id"] != first["batch_id"]
	})
	firstDone := be.events.waitFor(t, "first done", doneFor(first["batch_id"]))
	if hasBot(firstDone.data["ok"], cx) || hasBot(firstDone.data["failed"], cx) {
		t.Fatalf("%v", firstDone.data)
	}
	be.waitIdle()
}

func TestAScopedRestartAlreadyInTheRunningBatchIsCoveredOnce(t *testing.T) {
	be := newBulkEnv(t)
	cl, _ := be.pending("cl", "claude", claudeNotice)
	cx, _ := be.pending("cx", "codex", codexInstalled)
	release := be.gates.hold(cl)
	first := be.spawn()
	planned := rows(first["planned"])
	if len(planned) != 2 || planned[1]["bot_id"] != cx {
		t.Fatalf("%v", first)
	}
	scoped := be.spawnScoped("codex", "local")
	if scoped["restart_status"] != "already_covered" || scoped["batch_id"] != first["batch_id"] {
		t.Fatalf("%v", scoped)
	}
	close(release)
	be.events.waitFor(t, "done", doneFor(first["batch_id"]))
	be.waitIdle()
	n := 0
	for _, ev := range be.events.snapshot() {
		if ev.kind == "bots_restart_progress" && ev.data["bot_id"] == cx && ev.data["status"] == "restarting" {
			n++
		}
		if ev.kind != "bot_changed" && ev.data["batch_id"] != first["batch_id"] {
			t.Fatalf("an extra batch ran: %+v", ev)
		}
	}
	if n != 1 {
		t.Fatal(n)
	}
}

func TestAnUnscopedRestartBehindAScopedBatchIsDeferredAndRunsAfterIt(t *testing.T) {
	be := newBulkEnv(t)
	cl, _ := be.pending("cl", "claude", claudeNotice)
	cx, _ := be.pending("cx", "codex", codexInstalled)
	release := be.gates.hold(cx)
	scoped := be.spawnScoped("codex", "local")
	if len(rows(scoped["planned"])) != 1 {
		t.Fatalf("%v", scoped)
	}
	all := be.spawn()
	if all["restart_status"] != "deferred" || all["behind_batch_id"] != scoped["batch_id"] {
		t.Fatalf("%v", all)
	}
	if _, touched := be.events.find(func(ev event) bool { return ev.kind == "bots_restart_progress" && ev.data["bot_id"] == cl }); touched {
		t.Fatal("claude must wait")
	}
	close(release)
	be.events.waitFor(t, "claude follow-up", func(ev event) bool {
		return ev.kind == "bots_restart_progress" && ev.data["bot_id"] == cl && ev.data["batch_id"] != scoped["batch_id"]
	})
	be.waitIdle()
}

func TestAnUnscopedRestartFullyCoveredByTheScopedBatchJustJoinsIt(t *testing.T) {
	be := newBulkEnv(t)
	cx, cxRun := be.pending("cx", "codex", codexInstalled)
	cx2, _ := be.pending("cx2", "codex", codexInstalled)
	release := be.gates.hold(cx)
	scoped := be.spawnScoped("codex", "local")
	if !hasBot(scoped["planned"], cx2) {
		t.Fatalf("%v", scoped)
	}
	be.events.waitFor(t, "cx restarting", func(ev event) bool {
		return ev.kind == "bots_restart_progress" && ev.data["bot_id"] == cx && ev.data["status"] == "restarting"
	})
	be.exec("UPDATE runs SET update_notice=NULL WHERE id=?", cxRun)
	all := be.spawn()
	if all["already_running"] != true || all["batch_id"] != scoped["batch_id"] || (all["restart_status"] != nil && all["restart_status"] != "already_covered") {
		t.Fatalf("%v", all)
	}
	close(release)
	be.events.waitFor(t, "done", doneFor(scoped["batch_id"]))
	be.waitIdle()
	for _, ev := range be.events.snapshot() {
		if ev.kind != "bot_changed" && ev.data["batch_id"] != scoped["batch_id"] {
			t.Fatalf("an extra batch ran: %+v", ev)
		}
	}
}

func TestATargetTheRunningBatchAlreadyReachedDoesNotCountAsCovered(t *testing.T) {
	be := newBulkEnv(t)
	cx, _ := be.pending("cx", "codex", codexInstalled)
	release := be.gates.hold(cx)
	first := be.spawn()
	be.events.waitFor(t, "first reached cx", func(ev event) bool { return ev.kind == "bots_restart_progress" && ev.data["bot_id"] == cx })
	scoped := be.spawnScoped("codex", "local")
	if scoped["restart_status"] != "deferred" || scoped["behind_batch_id"] != first["batch_id"] {
		t.Fatalf("%v", scoped)
	}
	close(release)
	be.waitIdle()
	if be.lc.restartCount(cx) != 1 {
		t.Fatal(be.lc.restartCount(cx))
	}
}

func TestRestartOneWhenDueMapsEveryOutcome(t *testing.T) {
	be := newBulkEnv(t)
	ctx := context.Background()
	ok, _ := be.pending("ok", "claude", claudeNotice)
	if got := be.b.RestartOneWhenDue(ctx, ok); !got.Restarted() {
		t.Fatalf("%+v", got)
	}
	if got := be.b.RestartOneWhenDue(ctx, "gone"); !got.Dropped() || got.Reason != "no_longer_pending" {
		t.Fatalf("%+v", got)
	}
	busy := be.bot("busy", "claude", "p-local")
	be.exec("UPDATE runs SET update_notice=? WHERE id=?", claudeNotice, be.run(busy, "running", "working"))
	if got := be.b.RestartOneWhenDue(ctx, busy); !got.NotYet() || got.Reason != "working" {
		t.Fatalf("%+v", got)
	}
	failing, _ := be.pending("failing", "claude", claudeNotice)
	be.lc.restartErr[failing] = errInjected
	if got := be.b.RestartOneWhenDue(ctx, failing); !got.Dropped() || got.Reason != "restart_failed" {
		t.Fatalf("%+v", got)
	}
	lockBusy, _ := be.pending("lock-busy", "claude", claudeNotice)
	be.lc.restartErr[lockBusy] = ports.NewLcConflict("not_idle", map[string]any{"busy": "blocked"})
	if got := be.b.RestartOneWhenDue(ctx, lockBusy); !got.NotYet() || got.Reason != "blocked" {
		t.Fatalf("%+v", got)
	}
	var zero DueOutcome
	if zero.Restarted() || zero.NotYet() || zero.Dropped() {
		t.Fatal("zero outcome must not mean anything")
	}
}

func TestAZeroOrIncompleteBulkFailsClosed(t *testing.T) {
	t.Parallel()
	var z *Bulk
	if _, err := z.Spawn(context.Background()); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	var zv Bulk
	if _, err := zv.SpawnScoped(context.Background(), nil); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	if got := zv.RestartOneWhenDue(context.Background(), "b"); got.Restarted() {
		t.Fatal("zero Bulk must not restart")
	}
	zv.Close()
	if _, err := NewBulk(BulkDeps{}); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
}

func TestAStaleScopedFenceIsSupersededBeforeSelection(t *testing.T) {
	be := newBulkEnv(t)
	cx, run := be.pending("cx", "codex", codexInstalled)
	plan, err := be.b.SpawnScopedFenced(context.Background(), Scope{Kind: "codex", Host: "local"}, ports.HostFence{HostID: "local", Generation: 9})
	if err != nil || plan["restart_status"] != "superseded" || plan["batch_id"] != nil {
		t.Fatalf("%v %v", plan, err)
	}
	wrongHost, err := be.b.SpawnScopedFenced(context.Background(), Scope{Kind: "codex", Host: "local"}, ports.HostFence{HostID: "far", Generation: 1})
	if err != nil || wrongHost["restart_status"] != "superseded" {
		t.Fatalf("%v %v", wrongHost, err)
	}
	if be.activeRunID(cx) != run {
		t.Fatal("untouched")
	}
	plan, err = be.b.SpawnScopedFenced(context.Background(), Scope{Kind: "codex", Host: "local"}, ports.HostFence{HostID: "local", Generation: 1})
	if err != nil || plan["restart_status"] != "started" {
		t.Fatalf("%v %v", plan, err)
	}
	be.events.waitFor(t, "done", doneFor(plan["batch_id"]))
	be.lc.mu.Lock()
	fence := be.lc.restarts[0].fence
	be.lc.mu.Unlock()
	if fence == nil || fence.Generation != 1 {
		t.Fatalf("the restart must carry the request's fence: %+v", fence)
	}
}

func TestAFencedScopedRequestIsCoveredOnlyByARunningBatchOfTheSameAuthority(t *testing.T) {
	be := newBulkEnv(t)
	be.hosts.set("local", 2)
	cx, _ := be.pending("cx", "codex", codexInstalled)
	scope := Scope{Kind: "codex", Host: "local"}
	gen1 := ports.HostFence{HostID: "local", Generation: 1, Ticket: 1}
	gen2 := ports.HostFence{HostID: "local", Generation: 2, Ticket: 7}
	gen2b := ports.HostFence{HostID: "local", Generation: 2, Ticket: 9}
	for _, c := range []struct {
		name    string
		running *scopedRestart
		want    string
	}{
		{"older authority", &scopedRestart{scope: scope, fence: &gen1}, "deferred"},
		{"unscoped batch", nil, "deferred"},
		{"unfenced scoped batch", &scopedRestart{scope: scope}, "deferred"},
		{"same authority", &scopedRestart{scope: scope, fence: &gen2b}, "already_covered"},
	} {
		be.b.mu.Lock()
		be.b.running = &running{batchID: "batch-" + c.name, request: c.running, remaining: map[string]struct{}{cx: {}}}
		be.b.mu.Unlock()
		plan, err := be.b.SpawnScopedFenced(context.Background(), scope, gen2)
		be.b.mu.Lock()
		followups := be.b.running.followups
		be.b.running = nil
		be.b.mu.Unlock()
		if err != nil || plan["restart_status"] != c.want {
			t.Fatalf("%s: %v %v", c.name, plan, err)
		}
		queued := len(followups) == 1 && followups[0].fence != nil && followups[0].fence.SameAuthority(gen2)
		if queued != (c.want == "deferred") {
			t.Fatalf("%s: 必須同授權才算已涵蓋，否則排成 follow-up：%+v", c.name, followups)
		}
	}
	if be.lc.restartCount(cx) != 0 {
		t.Fatal("no restart was started by these coverage checks")
	}
}
