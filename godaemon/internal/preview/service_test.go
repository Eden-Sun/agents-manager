package preview

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestNewRefusesNilDependencies(t *testing.T) {
	if _, err := New(Deps{}); err == nil {
		t.Fatal()
	}
}

func TestStartOpensAPaneNextToTheBotInTheDetectedDir(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	body := r.start(bot, StartReq{})
	if body["status"] != "starting" || body["port"] != float64(5180) || body["dir"] != r.webDir() {
		t.Fatal(body)
	}
	sp := r.fake.spawns()
	if len(sp) != 1 || sp[0] != [3]string{"pane-" + bot, r.webDir(), "bunx vite --host 127.0.0.1 --port 5180 --strictPort"} {
		t.Fatal(sp)
	}
}

func TestStartDoesNotSpawnThroughTheFallbackWhenTheOwnerSessionIsUnreadable(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.fake.unresolvable.Store(true)
	r.startErr(bot, StartReq{})
	if len(r.fake.spawns()) != 0 || r.row(bot) != nil {
		t.Fatal("不能退回管理 session，也不能留下半套 row")
	}
}

func TestStartIsIdempotentWhileStartingOrRunning(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	first := r.start(bot, StartReq{})
	again := r.start(bot, StartReq{})
	if first["pane_id"] != again["pane_id"] {
		t.Fatal()
	}
	r.fake.listen(5180)
	if r.start(bot, StartReq{})["status"] != "running" || len(r.fake.spawns()) != 1 {
		t.Fatal("只開過一顆 pane")
	}
}

func TestAnExplicitRestartDoesNotSpawnWhenTheExistingPreviewCannotBeClosed(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.fake.closeFails.Store(true)
	if got := reason(t, r.startErr(bot, req("spawn", 0, ""))); got != "preview_stop_failed" {
		t.Fatal(got)
	}
	if len(r.fake.spawns()) != 1 || r.status(bot) != "starting" {
		t.Fatal()
	}
}

func TestTwoBotsGetDifferentPorts(t *testing.T) {
	r := newRig(t)
	a, b := r.runningBot("alfa"), r.runningBot("bravo")
	if r.start(a, StartReq{})["port"] != float64(5180) || r.start(b, StartReq{})["port"] != float64(5181) {
		t.Fatal()
	}
}

func TestAPortSomeoneElseIsListeningOnIsSkipped(t *testing.T) {
	r := newRig(t)
	r.fake.listen(5180)
	bot := r.runningBot("alfa")
	if r.start(bot, StartReq{})["port"] != float64(5181) {
		t.Fatal()
	}
}

func TestGetAdvancesStartingToRunningAndEmits(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	seq := r.events.seq.Load()
	if r.get(bot)["status"] != "starting" {
		t.Fatal()
	}
	r.fake.listen(5180)
	if r.get(bot)["status"] != "running" || r.events.seq.Load() <= seq {
		t.Fatal("preview_changed 有發出去")
	}
	sameJSON(t, r.stateMap()[bot], map[string]any{"status": "running", "port": 5180, "source": "spawned"})
}

func TestEveryPreviewBodySaysWhetherTheDevServerIsReachableFromElsewhere(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	if r.get(bot)["lan"] != false || r.start(bot, StartReq{})["lan"] != false {
		t.Fatal()
	}
	r.fake.listen(5180)
	running := r.get(bot)
	if running["status"] != "running" || running["lan"] != false || r.stop(bot)["lan"] != false {
		t.Fatal(running)
	}
	r.settings.lan.Store(true)
	if r.get(bot)["lan"] != true {
		t.Fatal("開著就是 true，不是寫死的")
	}
}

func TestNeverStartedIsOffAndAbsentFromState(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	off := r.get(bot)
	if off["status"] != "off" {
		t.Fatal(off)
	}
	sameJSON(t, off["candidates"], []string{r.webDir()})
	sameJSON(t, off["others"], []any{})
	if len(r.stateMap()) != 0 {
		t.Fatal()
	}
}

func TestAStartThatNeverListensFailsWithThePaneTail(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.fake.setTail("error: port 5180 is in use\n")
	r.backdateStart(bot)
	body := r.get(bot)
	if body["status"] != "failed" || !strings.Contains(body["error"].(string), "port 5180 is in use") {
		t.Fatal(body)
	}
	if r.start(bot, StartReq{})["port"] != float64(5180) {
		t.Fatal()
	}
}

func TestRetryClosesAFailedPreviewPaneBeforeSpawningAgain(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	first := r.start(bot, StartReq{})
	old := first["pane_id"].(string)
	r.backdateStart(bot)
	if r.get(bot)["status"] != "failed" || len(r.fake.closedPanes()) != 0 {
		t.Fatal("失敗當下仍保留 pane，應由重試清理")
	}
	second := r.start(bot, StartReq{})
	if !reflect.DeepEqual(r.fake.closedPanes(), []string{old}) || second["pane_id"] == first["pane_id"] {
		t.Fatal(r.fake.closedPanes())
	}
}

func TestStoppingAFailedPreviewDoesNotCloseAPaneReusedByAnotherActiveBot(t *testing.T) {
	r := newRig(t)
	bot, other := r.runningBot("alfa"), r.runningBot("bravo")
	reused := r.start(bot, StartReq{})["pane_id"].(string)
	r.backdateStart(bot)
	if r.get(bot)["status"] != "failed" {
		t.Fatal()
	}
	r.exec("UPDATE runs SET pane_id = ? WHERE bot_id = ?", reused, other)
	if !r.svc.StopForBot(r.ctx, bot) || len(r.fake.closedPanes()) != 0 || r.status(bot) != "off" {
		t.Fatal("a stale preview ID must not close the other bot's pane")
	}
}

func TestRetryingAFailedPreviewDoesNotCloseAPaneSeenAfterThePreviewRow(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	reused := r.start(bot, StartReq{})["pane_id"].(string)
	r.backdateStart(bot)
	if r.get(bot)["status"] != "failed" {
		t.Fatal()
	}
	updated := r.scalar("SELECT updated_at FROM bot_previews WHERE bot_id = ?", bot)
	firstSeen := time.Now().Add(time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	host := r.scalar("SELECT host FROM bot_previews WHERE bot_id = ?", bot)
	r.exec("INSERT INTO panes (pane_id, host, kind, last_output_at, first_seen, last_seen) VALUES (?, ?, 'shell', ?, ?, ?)", reused, host, firstSeen, firstSeen, firstSeen)
	if !(firstSeen > updated) {
		t.Fatal("test pane must be newer")
	}
	retry := r.start(bot, StartReq{})
	if len(r.fake.closedPanes()) != 0 || retry["pane_id"] == reused || retry["status"] != "starting" {
		t.Fatal(retry)
	}
}

func TestARunningPreviewWhoseViteDiedFailsAndOneWhosePaneWasClosedGoesOff(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.fake.listen(5180)
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	r.fake.unlisten(5180)
	if r.get(bot)["status"] != "failed" {
		t.Fatal()
	}
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.fake.listen(5180)
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	r.fake.killPane(pane)
	if r.get(bot)["status"] != "off" {
		t.Fatal()
	}
}

func TestStopClosesThePaneAndFreesThePort(t *testing.T) {
	r := newRig(t)
	a, b := r.runningBot("alfa"), r.runningBot("bravo")
	pane := r.start(a, StartReq{})["pane_id"].(string)
	sameJSON(t, r.stop(a), map[string]any{"status": "off", "lan": false})
	if !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) || r.get(a)["status"] != "off" || len(r.stateMap()) != 0 {
		t.Fatal()
	}
	if r.start(b, StartReq{})["port"] != float64(5180) {
		t.Fatal("5180 放出來了")
	}
	c := r.runningBot("charlie")
	sameJSON(t, r.stop(c), map[string]any{"status": "off", "lan": false})
	if len(r.fake.closedPanes()) != 1 {
		t.Fatal()
	}
}

func TestStopReportsFailureWhenThePreviewPaneCannotBeClosed(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.fake.closeFails.Store(true)
	_, err := r.svc.Stop(r.ctx, bot)
	if reason(t, err) != "preview_stop_failed" || r.status(bot) != "starting" || len(r.fake.closedPanes()) != 0 {
		t.Fatal(err)
	}
}

func TestStoppingTheBotTakesItsPreviewWithIt(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.svc.StopForBot(r.ctx, bot)
	if !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) || r.get(bot)["status"] != "off" {
		t.Fatal()
	}
}

func TestAPreviewWhoseBotNoLongerRunsIsReapedOnTheNextLook(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.exec("UPDATE runs SET state = 'exited' WHERE bot_id = ?", bot)
	if r.get(bot)["status"] != "off" || !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) {
		t.Fatal()
	}
}

func TestOnlyTopLevelUserBotsMayPreview(t *testing.T) {
	r := newRig(t)
	parent, child := r.runningBot("alfa"), r.runningBot("alfa-c")
	r.exec("UPDATE bots SET managed_by = 'child', parent_bot_id = ? WHERE id = ?", parent, child)
	if reason(t, r.startErr(child, StartReq{})) != "not_top_level" || len(r.fake.spawns()) != 0 {
		t.Fatal()
	}
}

func TestNoViteConfigListsWhatWasTried(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	bot := r.runningBot("alfa")
	_, err := r.svc.Start(r.ctx, bot, StartReq{})
	if reason(t, err) != "no_vite_config" {
		t.Fatal(err)
	}
	if tried := jsv(t, errBody(err)["tried"]).([]any); len(tried) != 9 || len(r.fake.spawns()) != 0 {
		t.Fatal(tried)
	}
}

func TestABotCwdOverridesTheProjectPathAndAStoppedBotCannotPreview(t *testing.T) {
	r := newRig(t)
	elsewhere := filepath.Join(r.dir, "elsewhere")
	_ = os.MkdirAll(elsewhere, 0o755)
	_ = os.WriteFile(filepath.Join(elsewhere, "vite.config.js"), nil, 0o644)
	bot := r.runningBot("alfa")
	r.exec("UPDATE bots SET cwd = ? WHERE id = ?", elsewhere, bot)
	if r.start(bot, StartReq{})["dir"] != elsewhere {
		t.Fatal()
	}
	idle := r.bot("bravo")
	if reason(t, r.startErr(idle, StartReq{})) != "bot_not_running" {
		t.Fatal()
	}
}

func TestARefusedSplitLeavesNoRowBehind(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.fake.spawnFails.Store(true)
	r.startErr(bot, StartReq{})
	if r.row(bot) != nil {
		t.Fatal()
	}
}

func TestTheLANFlagWidensTheBind(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.settings.lan.Store(true)
	r.start(bot, StartReq{})
	if !strings.Contains(r.fake.spawns()[0][2], "--host 0.0.0.0") {
		t.Fatal()
	}
}

func TestStartupReconcileMatchesRowsAgainstPanesAndPorts(t *testing.T) {
	r := newRig(t)
	a, b, c := r.runningBot("alfa"), r.runningBot("bravo"), r.runningBot("charlie")
	pa := r.start(a, StartReq{})["pane_id"].(string)
	r.start(b, StartReq{})
	r.start(c, StartReq{})
	r.fake.listen(5180)
	r.fake.listen(5181)
	if r.get(a)["status"] != "running" || r.get(b)["status"] != "running" {
		t.Fatal()
	}
	r.svc = r.newService()
	r.fake.killPane(pa)
	r.fake.unlisten(5181)
	r.fake.listen(5182)
	r.svc.ReconcileAll(r.ctx)
	if r.status(a) != "off" || r.status(b) != "failed" || r.status(c) != "running" {
		t.Fatal(r.status(a), r.status(b), r.status(c))
	}
}

func (r *rig) breakRuns() { r.rawExec("ALTER TABLE runs RENAME TO runs_broken") }
func (r *rig) fixRuns()   { r.rawExec("ALTER TABLE runs_broken RENAME TO runs") }

func TestAnUnreadableActiveRunNeverClosesAHealthyPreview(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.fake.listen(5180)
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	r.breakRuns()
	r.get(bot)
	r.svc.ReconcileAll(r.ctx)
	if len(r.fake.closedPanes()) != 0 || r.status(bot) != "running" {
		t.Fatal("健康的 vite pane 被關了")
	}
	r.fixRuns()
	if r.get(bot)["status"] != "running" || len(r.fake.closedPanes()) != 0 {
		t.Fatal()
	}
}

func TestStoppingWithAnUnreadableRunKeepsTheRowUntilTheOwnerSessionIsKnown(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.breakRuns()
	r.svc.StopForBot(r.ctx, bot)
	if len(r.fake.closedPanes()) != 0 || r.status(bot) != "starting" {
		t.Fatal()
	}
	r.fixRuns()
	r.svc.StopForBot(r.ctx, bot)
	if !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) || r.status(bot) != "off" {
		t.Fatal()
	}
}

func TestCleanupNeverGoesThroughAnotherSessionWhenTheOwnerSessionIsUnavailable(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.fake.unresolvable.Store(true)
	r.svc.StopForBot(r.ctx, bot)
	if len(r.fake.closedPanes()) != 0 || r.status(bot) != "starting" {
		t.Fatal()
	}
	r.exec("UPDATE runs SET state = 'exited' WHERE bot_id = ?", bot)
	r.get(bot)
	if len(r.fake.closedPanes()) != 0 || r.status(bot) != "starting" {
		t.Fatal()
	}
	r.fake.unresolvable.Store(false)
	if r.get(bot)["status"] != "off" || !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) {
		t.Fatal()
	}
}

func TestACloseThatFailsOrIsUnconfirmedDoesNotRecordOff(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.fake.closeFails.Store(true)
	r.svc.StopForBot(r.ctx, bot)
	if r.status(bot) != "starting" {
		t.Fatal()
	}
	r.fake.closeFails.Store(false)
	r.svc.StopForBot(r.ctx, bot)
	if !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) || r.status(bot) != "off" {
		t.Fatal()
	}
}

func TestTheStartingWatcherSurvivesAHerdrSessionThatIsBrieflyUnavailable(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.fake.unresolvable.Store(true)
	r.svc.spawnWatcher(bot)
	time.Sleep(400 * time.Millisecond)
	r.fake.unresolvable.Store(false)
	r.fake.listen(5180)
	if !eventually(t, func() bool { return r.status(bot) == "running" }) {
		t.Fatal("watcher 在 herdr 暫時拿不到時就結束了")
	}
}

func TestTheStartingWatcherSurvivesAnUnreadablePreviewRow(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.rawExec("ALTER TABLE bot_previews RENAME TO bot_previews_unreadable")
	before := r.svc.watcherTicks(bot)
	if !r.svc.spawnWatcher(bot) {
		t.Fatal()
	}
	if !eventually(t, func() bool { return r.svc.watcherTicks(bot) >= before+3 }) || !r.svc.isWatched(bot) {
		t.Fatal("讀不到那一列（暫時性）時 watcher 就結束了")
	}
	r.rawExec("ALTER TABLE bot_previews_unreadable RENAME TO bot_previews")
	r.fake.listen(5180)
	if !eventually(t, func() bool { return r.status(bot) == "running" }) {
		t.Fatal("恢復之後 watcher 要接著把它推到 running")
	}
}

func TestTheWatcherPromotesAStartingPreviewWithoutAnyoneAsking(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.svc.spawnWatcher(bot)
	r.fake.listen(5180)
	if !eventually(t, func() bool { return r.status(bot) == "running" }) {
		t.Fatal("the watcher never noticed the port")
	}
}

func TestASpawnedPreviewWhoseServerDiesAfterRunningFailsWithoutAnyoneAsking(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.fake.listen(5180)
	if !r.svc.spawnWatcher(bot) || !eventually(t, func() bool { return r.status(bot) == "running" }) {
		t.Fatal()
	}
	tick := r.svc.watcherTicks(bot)
	if !eventually(t, func() bool { return r.svc.watcherTicks(bot) >= tick+2 }) || !r.svc.isWatched(bot) {
		t.Fatal("running 之後 watcher 沒有繼續輪詢")
	}
	seq := r.events.seq.Load()
	r.fake.unlisten(5180)
	if !eventually(t, func() bool { return r.status(bot) == "failed" }) {
		t.Fatal("vite 掛了，沒人 GET 就沒人發現")
	}
	if !eventually(t, func() bool { return r.events.seq.Load() > seq }) || !eventually(t, func() bool { return !r.svc.isWatched(bot) }) {
		t.Fatal()
	}
}

func TestAnAttachedPreviewGoesOffByItselfWhenTheExternalServerExits(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.fake.vite(100, 5180, r.webDir())
	r.start(bot, req("attach", 5180, ""))
	if !r.svc.spawnWatcher(bot) {
		t.Fatal()
	}
	time.Sleep(300 * time.Millisecond)
	if r.status(bot) != "running" {
		t.Fatal()
	}
	r.fake.viteExits(5180)
	if !eventually(t, func() bool { return r.status(bot) == "off" }) || len(r.fake.closedPanes()) != 0 {
		t.Fatal()
	}
}

func TestThereIsOnlyOneMonitorPerBotAndAFinishedOneMakesRoom(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	if !r.svc.spawnWatcher(bot) || r.svc.spawnWatcher(bot) {
		t.Fatal()
	}
	r.svc.ReconcileAll(r.ctx)
	if r.svc.spawnWatcher(bot) {
		t.Fatal()
	}
	r.svc.StopForBot(r.ctx, bot)
	if !eventually(t, func() bool { return !r.svc.isWatched(bot) }) {
		t.Fatal()
	}
	r.start(bot, StartReq{})
	if !r.svc.spawnWatcher(bot) {
		t.Fatal()
	}
}

func TestStartupReconcileAlsoMonitorsAPreviewThatWasAlreadyRunning(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.fake.listen(5180)
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	r.svc = r.newService()
	r.svc.ReconcileAll(r.ctx)
	if !r.svc.isWatched(bot) {
		t.Fatal("重啟後 running 的預覽沒人看")
	}
	r.fake.unlisten(5180)
	if !eventually(t, func() bool { return r.status(bot) == "failed" }) {
		t.Fatal()
	}
}

func TestAutoAttachesToAViteAlreadyRunningInTheSameCheckout(t *testing.T) {
	r := newRig(t)
	r.fake.vite(4242, 5241, r.webDir())
	bot := r.runningBot("alfa")
	body := r.start(bot, StartReq{})
	if body["status"] != "running" || body["source"] != "attached" || body["port"] != float64(5241) || body["pid"] != float64(4242) || body["pane_id"] != nil {
		t.Fatal(body)
	}
	if len(r.fake.spawns()) != 0 {
		t.Fatal("接上就不另起")
	}
	sameJSON(t, r.stateMap()[bot], map[string]any{"status": "running", "port": 5241, "source": "attached"})
}

func TestAnotherCheckoutIsListedNotAttachedAndASpawnFollows(t *testing.T) {
	r := newRig(t)
	r.fake.vite(1, 5173, "/somewhere/agents-manager-main/web")
	r.fake.repo("/somewhere/agents-manager-main/web", "/git/am/.git", "")
	r.fake.repo(r.repo, "/git/am/.git", "")
	bot := r.runningBot("alfa")
	body := r.start(bot, StartReq{})
	if body["source"] != "spawned" || len(r.fake.spawns()) != 1 || body["port"] != float64(5180) {
		t.Fatal(body)
	}
	r.stop(bot)
	sameJSON(t, r.get(bot)["others"], []any{map[string]any{"port": 5173, "dir": "/somewhere/agents-manager-main/web", "pid": 1, "kind": "vite", "relation": "same_repo", "repo": "am"}})
}

func TestDisconnectingAnAttachedPreviewNeverTouchesTheOthersServer(t *testing.T) {
	r := newRig(t)
	r.fake.vite(4242, 5241, r.webDir())
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	sameJSON(t, r.stop(bot), map[string]any{"status": "off", "lan": false})
	if len(r.fake.closedPanes()) != 0 || !r.fake.hasVite(4242) {
		t.Fatal()
	}
	r.start(bot, StartReq{})
	r.svc.StopForBot(r.ctx, bot)
	if len(r.fake.closedPanes()) != 0 || r.get(bot)["status"] != "off" {
		t.Fatal()
	}
}

func TestDeletingABotDisconnectsItsAttachedPreviewAndFreesThePortForAnotherBot(t *testing.T) {
	r := newRig(t)
	r.fake.vite(4242, 5241, r.webDir())
	bot := r.runningBot("alfa")
	if r.start(bot, StartReq{})["source"] != "attached" {
		t.Fatal()
	}
	r.exec("UPDATE bots SET deleted_at = ? WHERE id = ?", db.Now(), bot)
	if !r.svc.StopForBot(r.ctx, bot) {
		t.Fatal()
	}
	if len(r.fake.closedPanes()) != 0 || !r.fake.hasVite(4242) || r.status(bot) != "off" {
		t.Fatal()
	}
	if _, ok := r.stateMap()[bot]; ok {
		t.Fatal("不再出現在 /api/state")
	}
	other := r.runningBot("bravo")
	body := r.start(other, StartReq{})
	if body["status"] != "running" || body["source"] != "attached" || body["port"] != float64(5241) {
		t.Fatal(body)
	}
}

func TestAnAttachedPreviewGoesOffWhenThatServerExitsEvenWithoutARunningBot(t *testing.T) {
	r := newRig(t)
	r.fake.vite(4242, 5241, r.webDir())
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.exec("UPDATE runs SET state = 'exited' WHERE bot_id = ?", bot)
	if r.get(bot)["status"] != "running" {
		t.Fatal("接上的只看它自己的 port")
	}
	r.fake.viteExits(5241)
	if r.get(bot)["status"] != "off" || len(r.fake.closedPanes()) != 0 {
		t.Fatal()
	}
}

func TestAttachModeNeedsAPortThatReallyIsAVite(t *testing.T) {
	r := newRig(t)
	r.fake.listen(9000)
	r.fake.vite(7, 3001, "/somewhere/hermes/apps/web")
	bot := r.runningBot("alfa")
	if !isBad(r.startErr(bot, req("attach", 0, ""))) {
		t.Fatal()
	}
	if reason(t, r.startErr(bot, req("attach", 9000, ""))) != "not_vite" {
		t.Fatal()
	}
	body := r.start(bot, req("attach", 3001, ""))
	if body["source"] != "attached" || body["dir"] != "/somewhere/hermes/apps/web" {
		t.Fatal(body)
	}
}

func TestAnAttachedPreviewDoesNotSilentlyFollowAnUnrelatedProcessThatReusedThePort(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.fake.vite(100, 5180, r.webDir())
	r.start(bot, req("attach", 5180, ""))
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	r.fake.viteExits(5180)
	r.fake.server(200, 5180, "/other/web", "vite")
	seq := r.events.seq.Load()
	if r.get(bot)["status"] != "off" || r.events.seq.Load() <= seq {
		t.Fatal("身份變了要推 preview_changed")
	}
	r.fake.viteExits(5180)
	r.fake.vite(300, 5180, r.webDir())
	r.start(bot, req("attach", 5180, ""))
	r.fake.viteExits(5180)
	r.fake.listen(5180)
	if r.get(bot)["status"] != "off" || len(r.fake.closedPanes()) != 0 {
		t.Fatal()
	}
}

func TestAnAttachedPreviewFollowsTheSameAppRestartingWithANewPID(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.fake.vite(100, 5180, r.webDir())
	r.start(bot, req("attach", 5180, ""))
	r.fake.viteExits(5180)
	r.fake.vite(101, 5180, r.webDir())
	if r.get(bot)["status"] != "running" || *r.row(bot).PID != 101 {
		t.Fatal()
	}
	r.fake.scanFails.Store(true)
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	r.fake.scanFails.Store(false)
	r.fake.clearVites()
	if r.get(bot)["status"] != "off" {
		t.Fatal()
	}
}

func TestAStaleAttachSelectionFailsInsteadOfAttachingWhateverTookThePort(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.fake.vite(100, 5180, r.webDir())
	r.fake.viteExits(5180)
	r.fake.server(200, 5180, "/other/web", "vite")
	stale := req("attach", 5180, r.webDir())
	stale.PID = pid32(100)
	if reason(t, r.startErr(bot, stale)) != "stale_selection" || r.row(bot) != nil {
		t.Fatal()
	}
	reason(t, r.startErr(bot, req("attach", 5180, r.webDir())))
	good := req("attach", 5180, "/other/web")
	good.PID = pid32(200)
	if r.start(bot, good)["pid"] != float64(200) {
		t.Fatal()
	}
	r.fake.viteExits(5180)
	r.fake.vite(101, 5180, "/other/web")
	pidOnly := req("attach", 5180, "")
	pidOnly.PID = pid32(200)
	if reason(t, r.startErr(bot, pidOnly)) != "stale_selection" {
		t.Fatal()
	}
}

func TestSpawnModeAndDirChoiceOverrideAutoAndReplaceALivePreview(t *testing.T) {
	r := newRig(t)
	site := filepath.Join(r.repo, "apps", "site")
	_ = os.MkdirAll(site, 0o755)
	_ = os.WriteFile(filepath.Join(site, "vite.config.ts"), nil, 0o644)
	r.fake.vite(4242, 5241, r.webDir())
	bot := r.runningBot("alfa")
	first := r.start(bot, StartReq{})
	if first["source"] != "attached" || len(first["candidates"].([]any)) != 2 {
		t.Fatal(first)
	}
	second := r.start(bot, req("spawn", 0, site))
	if second["source"] != "spawned" || second["dir"] != site || len(r.fake.closedPanes()) != 0 || !r.fake.hasVite(4242) {
		t.Fatal(second)
	}
	if !isBad(r.startErr(bot, req("spawn", 0, "/not/a/candidate"))) || !isBad(r.startErr(bot, req("bogus", 0, ""))) {
		t.Fatal()
	}
}

func TestASpawnedPreviewIsStillClosedByStop(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.stop(bot)
	if !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) {
		t.Fatal()
	}
}

func TestPreviewStopRefusesAHandedOffBotWithoutTouchingItsPane(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("preview-handed")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.exec("UPDATE runs SET state='exited', ended_at=? WHERE bot_id=?", db.Now(), bot)
	r.exec("UPDATE projects SET handed_off_to='mac' WHERE id=?", r.projectID)
	_, err := r.svc.Stop(r.ctx, bot)
	if reason(t, err) != "handed_off" || !r.fake.isAlive(pane) || len(r.fake.closedPanes()) != 0 {
		t.Fatal(err)
	}
}

func TestOthersListsEveryLocalViteWithItsRelation(t *testing.T) {
	r := newRig(t)
	mine := r.webDir()
	r.fake.repo(r.repo, "/git/am/.git", "git@h:me/am.git")
	r.fake.repo(mine, "/git/am/.git", "git@h:me/am.git")
	r.fake.vite(9, 5299, mine)
	r.fake.vite(1, 5173, "/x/am-main/web")
	r.fake.repo("/x/am-main/web", "/git/am/.git", "git@h:me/am.git")
	r.fake.vite(2, 5174, "/x/am-clone/web")
	r.fake.repo("/x/am-clone/web", "/git/clone/.git", "git@h:me/am.git")
	r.fake.vite(3, 3001, "/x/hermes/apps/web")
	r.fake.repo("/x/hermes/apps/web", "/git/sample-agents/.git", "git@h:me/hermes.git")
	r.fake.vite(4, 3002, "/x/not-git/web")
	bot := r.runningBot("alfa")
	var got []string
	for _, o := range r.get(bot)["others"].([]any) {
		m := o.(map[string]any)
		got = append(got, strings.Join([]string{jsonNum(m["port"]), m["relation"].(string), m["repo"].(string)}, ":"))
	}
	want := []string{"5299:same_dir:am", "5173:same_repo:am", "5174:same_repo:clone", "3001:other:sample-agents", "3002:other:web"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestEveryViteIsOtherWhenTheBotsOwnRepoCannotBeRead(t *testing.T) {
	r := newRig(t)
	r.fake.vite(1, 5173, "/x/am-main/web")
	r.fake.repo("/x/am-main/web", "/git/am/.git", "")
	bot := r.runningBot("alfa")
	if r.get(bot)["others"].([]any)[0].(map[string]any)["relation"] != "other" {
		t.Fatal()
	}
}

func TestAttachAcceptsAViteOfAnotherProjectAndRecordsItsDir(t *testing.T) {
	r := newRig(t)
	r.fake.vite(7, 3001, "/x/hermes/apps/web")
	bot := r.runningBot("alfa")
	body := r.start(bot, req("attach", 3001, ""))
	if body["source"] != "attached" || body["dir"] != "/x/hermes/apps/web" || body["port"] != float64(3001) || body["pid"] != float64(7) {
		t.Fatal(body)
	}
	r.stop(bot)
	if r.start(bot, StartReq{})["source"] != "spawned" {
		t.Fatal()
	}
}

func TestABotWithNoViteConfigStillGetsRelationsFromItsOwnDir(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	r.fake.repo(r.repo, "/git/wt/.git", "")
	r.fake.vite(3, 3001, "/x/wt/webui/apps/web")
	r.fake.repo("/x/wt/webui/apps/web", "/git/wt/.git", "")
	r.fake.vite(4, 3002, "/x/other/web")
	r.fake.repo("/x/other/web", "/git/other/.git", "")
	bot := r.runningBot("alfa")
	off := r.get(bot)
	sameJSON(t, off["candidates"], []any{})
	var rel []string
	for _, o := range off["others"].([]any) {
		m := o.(map[string]any)
		rel = append(rel, m["relation"].(string)+":"+m["repo"].(string))
	}
	if !reflect.DeepEqual(rel, []string{"same_repo:wt", "other:other"}) {
		t.Fatal(rel)
	}
}

func TestTheRealFilesystemSearchFindsANestedAppAndSkipsNodeModules(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	app := filepath.Join(r.repo, "webui", "apps", "web")
	_ = os.MkdirAll(app, 0o755)
	_ = os.WriteFile(filepath.Join(app, "vite.config.ts"), nil, 0o644)
	nm := filepath.Join(r.repo, "node_modules", "pkg")
	_ = os.MkdirAll(nm, 0o755)
	_ = os.WriteFile(filepath.Join(nm, "vite.config.js"), nil, 0o644)
	bot := r.runningBot("alfa")
	body := r.start(bot, StartReq{})
	if body["dir"] != app {
		t.Fatal(body)
	}
	sameJSON(t, body["candidates"], []string{app})
}

func TestADevScriptDirectoryIsSpawnedWithBunRunDevAndThePortIsObserved(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	writePkg(t, r.repo, "next dev")
	bot := r.runningBot("alfa")
	body := r.start(bot, StartReq{})
	if body["status"] != "starting" || body["command"] != "bun run dev -- -H 127.0.0.1" || body["kind"] != "next" || body["port"] != nil {
		t.Fatal(body)
	}
	if sp := r.fake.spawns()[0]; sp[2] != "bun run dev -- -H 127.0.0.1" || sp[1] != r.repo {
		t.Fatal(sp)
	}
	if r.get(bot)["status"] != "starting" {
		t.Fatal()
	}
	r.fake.paneListens(body["pane_id"].(string), 3200)
	seen := r.get(bot)
	if seen["status"] != "running" || seen["port"] != float64(3200) {
		t.Fatal(seen)
	}
	sameJSON(t, r.stateMap()[bot], map[string]any{"status": "running", "port": 3200, "source": "spawned"})
	r.fake.unlisten(3200)
	if r.get(bot)["status"] != "failed" {
		t.Fatal()
	}
}

func TestADevServerThatBindsAPublicAddressFailsAndItsPaneIsClosed(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	writePkg(t, r.repo, "vite")
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.fake.paneListensOn(pane, "*", 3200)
	seen := r.get(bot)
	if seen["status"] != "failed" {
		t.Fatal(seen)
	}
	if e, _ := seen["error"].(string); !strings.Contains(e, "*") || !strings.Contains(e, "allow_lan") {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) || seen["pane_id"] != nil {
		t.Fatal("那顆 server 還在對外聽，pane 一定要收掉")
	}
}

func TestADevServerThatRebindsToAPublicAddressLaterIsCaughtToo(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	writePkg(t, r.repo, "vite")
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.fake.paneListensOn(pane, "127.0.0.1", 3200)
	if r.get(bot)["status"] != "running" || len(r.fake.closedPanes()) != 0 {
		t.Fatal()
	}
	r.fake.paneListensOn(pane, "*", 3200)
	seen := r.get(bot)
	if seen["status"] != "failed" || !strings.Contains(seen["error"].(string), "*") || !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) {
		t.Fatal(seen)
	}
}

func TestRepeatedRechecksNeverFailALoopbackPreview(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	writePkg(t, r.repo, "vite")
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.fake.paneListensOn(pane, "127.0.0.1", 3200)
	for i := 0; i < 5; i++ {
		if r.get(bot)["status"] != "running" {
			t.Fatal(i)
		}
	}
	if len(r.fake.closedPanes()) != 0 {
		t.Fatal()
	}
}

func TestRechecksNeverTouchAnAttachedServer(t *testing.T) {
	r := newRig(t)
	r.fake.vite(44112, 3300, r.repo)
	bot := r.runningBot("alfa")
	if r.start(bot, req("attach", 3300, ""))["source"] != "attached" {
		t.Fatal()
	}
	for i := 0; i < 3; i++ {
		if r.get(bot)["status"] != "running" {
			t.Fatal()
		}
	}
	if len(r.fake.closedPanes()) != 0 {
		t.Fatal()
	}
}

func TestALoopbackDevServerIsNotAffectedByTheBindCheck(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	writePkg(t, r.repo, "vite")
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.fake.paneListensOn(pane, "127.0.0.1", 3200)
	r.fake.paneListensOn(pane, "[::1]", 3200)
	seen := r.get(bot)
	if seen["status"] != "running" || seen["port"] != float64(3200) || len(r.fake.closedPanes()) != 0 {
		t.Fatal(seen)
	}
}

func TestPreviewRebindDuringCleanupDoesNotEndTrackingOrCloseAReusedPane(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.settings.lan.Store(true)
	body := r.start(bot, StartReq{})
	pane := body["pane_id"].(string)
	port := uint16(body["port"].(float64))
	r.fake.paneListensOn(pane, "192.0.2.33", port)
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	r.fake.closeFails.Store(true)
	r.fake.unlisten(port)
	r.settings.lan.Store(false)
	r.svc.RestrictLocalPreviews(r.ctx)
	if !r.row(bot).RestrictionPending() {
		t.Fatal()
	}
	r.fake.listen(port)
	if !r.svc.isWatched(bot) || !r.row(bot).RestrictionPending() {
		t.Fatal()
	}
	r.exec("INSERT INTO panes (pane_id, host, kind, last_output_at, first_seen, last_seen) VALUES (?, 'local', 'shell', '2099-01-01', '2099-01-01', '2099-01-01')", pane)
	r.fake.closeFails.Store(false)
	r.get(bot)
	if len(r.fake.closedPanes()) != 0 || r.row(bot).PaneID != nil {
		t.Fatal()
	}
}

func TestExposedPreviewStaysTrackedUntilItsListenerHasStopped(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.settings.lan.Store(true)
	body := r.start(bot, StartReq{})
	pane := body["pane_id"].(string)
	port := uint16(body["port"].(float64))
	second := port + 1
	r.fake.paneListensOn(pane, "192.0.2.33", port)
	r.fake.paneListensOn(pane, "192.0.2.33", second)
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	r.fake.closeFails.Store(true)
	r.fake.loopbackUnreachable.Store(true)
	r.settings.lan.Store(false)
	r.svc.RestrictLocalPreviews(r.ctx)
	if r.fake.closeAttempts.Load() != 3 || len(r.fake.closedPanes()) != 0 {
		t.Fatal(r.fake.closeAttempts.Load())
	}
	pending := r.get(bot)
	if pending["status"] != "failed" || pending["pane_id"] != pane || !strings.Contains(pending["error"].(string), "仍在監聽") {
		t.Fatal(pending)
	}
	taken := func() map[uint16]bool {
		m, err := takenPorts(r.ctx, r.store)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if !taken()[port] || !taken()[second] {
		t.Fatal()
	}
	r.fake.closeFails.Store(false)
	if r.svc.StopForBot(r.ctx, bot) {
		t.Fatal("closing the pane alone does not stop tracking the port")
	}
	if !reflect.DeepEqual(r.fake.closedPanes(), []string{pane}) || !taken()[port] {
		t.Fatal()
	}
	r.fake.portUnknown.Store(true)
	r.fake.unlisten(port)
	if !strings.Contains(r.get(bot)["error"].(string), "仍在監聽") {
		t.Fatal()
	}
	r.fake.portUnknown.Store(false)
	if !strings.Contains(r.get(bot)["error"].(string), "仍在監聽") {
		t.Fatal()
	}
	r.fake.unlisten(second)
	if strings.Contains(r.get(bot)["error"].(string), "仍在監聽") || taken()[port] || taken()[second] {
		t.Fatal()
	}
}

func TestTheLANFlagAllowsAPublicDevServer(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	writePkg(t, r.repo, "vite")
	r.settings.lan.Store(true)
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.fake.paneListensOn(pane, "*", 3200)
	if r.get(bot)["status"] != "running" || len(r.fake.closedPanes()) != 0 {
		t.Fatal()
	}
}

func TestEvenTheDaemonsOwnViteCommandIsVerifiedAgainstTheRealAddress(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	body := r.start(bot, StartReq{})
	if !strings.Contains(body["command"].(string), "--host 127.0.0.1") {
		t.Fatal()
	}
	r.fake.paneListensOn(body["pane_id"].(string), "0.0.0.0", uint16(body["port"].(float64)))
	seen := r.get(bot)
	if seen["status"] != "failed" || !strings.Contains(seen["error"].(string), "0.0.0.0") {
		t.Fatal(seen)
	}
}

func TestAnUnreadableAddressProbeNeverFailsThePreview(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	body := r.start(bot, StartReq{})
	r.fake.listen(uint16(body["port"].(float64)))
	r.fake.paneListenersFails.Store(true)
	seen := r.get(bot)
	if seen["status"] != "running" || seen["port"] != body["port"] {
		t.Fatal(seen)
	}
}

func TestAnAttachedServerIsNeverFailedForItsBindAddress(t *testing.T) {
	r := newRig(t)
	r.fake.vite(44112, 3300, r.repo)
	bot := r.runningBot("alfa")
	if r.start(bot, req("attach", 3300, ""))["source"] != "attached" {
		t.Fatal()
	}
	if r.get(bot)["status"] != "running" || len(r.fake.closedPanes()) != 0 {
		t.Fatal()
	}
}

func TestADevScriptThatNeverListensFailsAfter60sWithThePaneTail(t *testing.T) {
	r := newRig(t)
	writePkg(t, r.webDir(), "vite")
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.fake.setTail("error: script dev exited\n")
	r.backdateStart(bot)
	body := r.get(bot)
	if body["status"] != "failed" || !strings.Contains(body["error"].(string), "script dev exited") {
		t.Fatal(body)
	}
}

func TestAnUnreadableDevScriptPortsReadDoesNotCountAsATimeout(t *testing.T) {
	r := newRig(t)
	writePkg(t, r.webDir(), "vite")
	bot := r.runningBot("alfa")
	pane := r.start(bot, StartReq{})["pane_id"].(string)
	r.backdateStart(bot)
	r.fake.paneListenersFails.Store(true)
	body := r.get(bot)
	if body["status"] != "starting" || body["pane_id"] != pane || body["port"] != nil {
		t.Fatal(body)
	}
}

func TestOffStateShowsTheCommandItWouldRunPerCandidate(t *testing.T) {
	r := newRig(t)
	site := filepath.Join(r.repo, "apps", "site")
	writePkg(t, site, "next dev")
	bot := r.runningBot("alfa")
	off := r.get(bot)
	sameJSON(t, off["candidates"], []string{r.webDir(), site})
	if off["command"] != "bunx vite --host 127.0.0.1 --port 5180 --strictPort" {
		t.Fatal(off["command"])
	}
	sameJSON(t, off["candidate_info"], []any{
		map[string]any{"dir": r.webDir(), "command": "bunx vite --host 127.0.0.1 --port 5180 --strictPort"},
		map[string]any{"dir": site, "command": "bun run dev -- -H 127.0.0.1"},
	})
}

func TestAutoAttachesToANonViteServerRunningInTheBotsOwnDir(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	r.fake.server(44112, 3200, r.repo, "next")
	bot := r.runningBot("alfa")
	body := r.start(bot, StartReq{})
	if body["source"] != "attached" || body["kind"] != "next" || body["port"] != float64(3200) || len(r.fake.spawns()) != 0 {
		t.Fatal(body)
	}
}

func TestOthersCarryTheKindAndAServerInTheProjectDirIsSameDirEvenWithoutCandidates(t *testing.T) {
	r := newRig(t)
	_ = os.Remove(filepath.Join(r.webDir(), "vite.config.ts"))
	r.fake.server(1, 3200, r.repo, "next")
	r.fake.server(2, 6006, "/x/other/sb", "storybook")
	bot := r.runningBot("alfa")
	off := r.get(bot)
	sameJSON(t, off["candidates"], []any{})
	var got []string
	for _, o := range off["others"].([]any) {
		m := o.(map[string]any)
		got = append(got, m["kind"].(string)+":"+m["relation"].(string))
	}
	if !reflect.DeepEqual(got, []string{"next:same_dir", "storybook:other"}) {
		t.Fatal(got)
	}
}

func jsonNum(v any) string {
	f, _ := v.(float64)
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func errBody(err error) map[string]any {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc.Body
	}
	return nil
}

func TestAFinishedWatchersLateCleanupNeverDropsANewerWatcher(t *testing.T) {
	r := newRig(t)
	bot := r.runningBot("alfa")
	r.start(bot, StartReq{})
	r.svc.mu.Lock()
	r.svc.watchSeq++
	old := r.svc.watchSeq
	r.svc.watched[bot] = old
	r.svc.mu.Unlock()
	r.svc.unwatch(bot, old)
	if !r.svc.spawnWatcher(bot) {
		t.Fatal()
	}
	r.svc.unwatch(bot, old)
	if !r.svc.isWatched(bot) || r.svc.spawnWatcher(bot) {
		t.Fatal("舊那一代的收尾清掉了新註冊的 watcher")
	}
}
