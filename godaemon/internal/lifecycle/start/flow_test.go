package start

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func lcKind(err error) ports.LcErrorKind {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc.Kind
	}
	return ""
}

func lcBody(err error) map[string]any {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc.Body
	}
	return nil
}

func (e *env) activeRun(bot string) *db.Run {
	e.t.Helper()
	r, err := activeRun(context.Background(), e.svc, bot)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func refuseRunState(state string) string {
	return fmt.Sprintf("CREATE TRIGGER refuse_%s BEFORE UPDATE OF state ON runs WHEN NEW.state='%s' BEGIN SELECT RAISE(ABORT, 'refused %s'); END;", state, state, state)
}

const failRunMapping = "CREATE TRIGGER fail_run_mapping BEFORE UPDATE OF workspace_id, pane_id, tab_id ON runs BEGIN SELECT RAISE(ABORT, 'forced run mapping failure'); END;"

func lastStartArgs(e *env) []string {
	calls := e.sw.herdr.callsTo("agent.start")
	if len(calls) == 0 {
		e.t.Fatal("no agent.start")
	}
	return calls[len(calls)-1]["args"].([]string)
}

func TestAStartingBotGetsATabOfItsOwnAndTheFirstReusesTheRootPane(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	a := e.bot("alfa", "claude")
	runA, err := e.svc.StartBot(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if e.sw.herdr.callsTo("tab.create") != nil {
		t.Fatal("第一顆直接用新 workspace 的 root pane")
	}
	ra := e.activeRun(a.ID)
	if ra.ID != runA || ra.State != "running" || ra.AgentStatus != "idle" || str(ra.PaneID) == "" || str(ra.TabID) == "" {
		t.Fatalf("%+v", ra)
	}
	sameList(t, e.values("SELECT workspace_id FROM projects WHERE id='p'"), []string{str(ra.WorkspaceID)})
	b := e.bot("bravo", "claude")
	if _, err := e.svc.StartBot(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	rb := e.activeRun(b.ID)
	if len(e.sw.herdr.callsTo("workspace.create")) != 1 || len(e.sw.herdr.callsTo("tab.create")) != 1 {
		t.Fatal("第二顆用既有 workspace 開自己的 tab", e.sw.herdr.methods())
	}
	if str(rb.WorkspaceID) != str(ra.WorkspaceID) || str(rb.TabID) == str(ra.TabID) {
		t.Fatalf("%+v %+v", ra, rb)
	}
	if !slices.Contains(e.sw.pretrusted, "/work/p") {
		t.Fatal("每次啟動都先信任 cwd", e.sw.pretrusted)
	}
	if got := str(ra.AgentName); got != e.AgentName("proj", a.ID) {
		t.Fatal(got)
	}
}

func TestABotWithItsOwnDirectoryDoesNotRunInAFreshWorkspaceRootOpenedElsewhere(t *testing.T) {
	e := newEnv(t, "")
	resp := e.bot("responder", "claude")
	e.exec("UPDATE bots SET cwd='/work/AGM-responder' WHERE id=?", resp.ID)
	if _, err := e.svc.StartBot(context.Background(), resp.ID); err != nil {
		t.Fatal(err)
	}
	if c := e.sw.herdr.callsTo("workspace.create"); len(c) != 1 || c[0]["cwd"] != "/work/p" {
		t.Fatal("workspace 仍以專案目錄建立", c)
	}
	tc := e.sw.herdr.callsTo("tab.create")
	if len(tc) != 1 || tc[0]["cwd"] != "/work/AGM-responder" {
		t.Fatal(tc)
	}
	run := e.activeRun(resp.ID)
	tabs := e.sw.herdr.tabsIn(str(run.WorkspaceID))
	if len(tabs) != 1 || !slices.Contains(tabs[0].panes, str(run.PaneID)) {
		t.Fatalf("root 的 tab 關掉了，只剩協調者自己的：%+v", tabs)
	}
	if !slices.Contains(e.sw.herdr.methods(), "pane.close") {
		t.Fatal("root pane closed")
	}
}

func TestARunMappingFailureClosesTheNewPaneAndTab(t *testing.T) {
	e := newEnv(t, failRunMapping)
	bot := e.bot("alfa", "claude")
	_, err := e.svc.StartBot(context.Background(), bot.ID)
	if lcKind(err) != ports.LcUpstream || !strings.Contains(err.Error(), "forced run mapping failure") {
		t.Fatal(err)
	}
	ws := e.values("SELECT workspace_id FROM projects WHERE id='p'")[0]
	if len(e.sw.herdr.tabsIn(ws)) != 0 {
		t.Fatal("the failed start left a tab behind")
	}
	m := e.sw.herdr.methods()
	if !slices.Contains(m, "pane.close") || !slices.Contains(m, "tab.close") {
		t.Fatal(m)
	}
	sameList(t, e.values("SELECT state FROM runs WHERE bot_id=?", bot.ID), []string{"exited"})
}

func TestAStartWhoseRunningStateCannotBeRecordedIsNotReportedAsStarted(t *testing.T) {
	e := newEnv(t, refuseRunState("running"))
	bot := e.bot("alfa", "claude")
	_, err := e.svc.StartBot(context.Background(), bot.ID)
	if lcKind(err) != ports.LcUncommitted {
		t.Fatal("要 503 start_state_uncommitted", err)
	}
	run := e.activeRun(bot.ID)
	if run == nil || run.State != "starting" || lcBody(err)["error"] != "start_state_uncommitted" || lcBody(err)["run_id"] != run.ID {
		t.Fatal(run, err)
	}
	if slices.Contains(e.sw.herdr.methods(), "pane.close") || len(e.sw.herdr.callsTo("agent.start")) != 1 {
		t.Fatal("活著的 agent 不收", e.sw.herdr.methods())
	}
	sameList(t, e.settles, []string{run.ID + ":reconcile"})
}

func TestAFailedStartThatCouldNotRecordTheExitDoesNotLeaveAZombie(t *testing.T) {
	e := newEnv(t, failRunMapping+refuseRunState("exited"))
	ctx := context.Background()
	bot := e.bot("alfa", "claude")
	_, err := e.svc.StartBot(ctx, bot.ID)
	if !strings.Contains(fmt.Sprint(err), "forced run mapping failure") {
		t.Fatal(err)
	}
	run := e.activeRun(bot.ID)
	if run == nil || !slices.Contains(e.sw.herdr.methods(), "pane.close") {
		t.Fatal("exited 寫不進去，DB 上還是 starting；pane 照樣收掉")
	}
	sameList(t, e.settles, []string{run.ID + ":reconcile"})
}

func TestAStartDoesNotBringBackARunAnotherPathAlreadyEnded(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("alfa", "claude")
	e.sw.afterStart = func(runID string) {
		e.exec("UPDATE runs SET state='exited', ended_at=? WHERE id=?", db.Now(), runID)
	}
	_, err := e.svc.StartBot(context.Background(), bot.ID)
	if lcKind(err) != ports.LcUpstream || !strings.Contains(err.Error(), "ended while it was starting") {
		t.Fatal(err)
	}
	sameList(t, e.values("SELECT state FROM runs WHERE bot_id=?", bot.ID), []string{"exited"})
}

func endedRun(e *env, bot db.Bot, pane, terminal, session, name string, effort *string) string {
	id := db.NewULID()
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, ended_at, pane_id, terminal_id, native_session_id, agent_name, runtime_effort, runtime_identity) VALUES (?,?,'exited','idle',?,?,?,?,?,?,?,'')",
		id, bot.ID, db.Now(), db.Now(), pane, terminal, session, name, orNil(effort))
	return id
}

func TestAStartThatHitsItsOwnSurvivingAgentReattachesToIt(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("alfa", "claude")
	name := e.AgentName("proj", bot.ID)
	e.sw.herdr.occupy(name, "pane-alive", "term-1", "claude", "child-session")
	endedRun(e, bot, "pane-alive", "term-1", "parent-session", name, nil)
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "agent_name_taken", Message: "taken"}
	if _, err := e.svc.StartBot(context.Background(), bot.ID); err != nil {
		t.Fatal("撞名的占用者是自己的舊行程：接回去", err)
	}
	run := e.activeRun(bot.ID)
	if run.State != "running" || str(run.PaneID) != "pane-alive" || str(run.TerminalID) != "term-1" || str(run.NativeSessionID) != "parent-session" {
		t.Fatalf("%+v", run)
	}
	if len(e.sw.herdr.callsTo("agent.start")) != 1 {
		t.Fatal("不再開第二顆")
	}
	closed := e.sw.herdr.callsTo("pane.close")
	if len(closed) == 0 {
		t.Fatal("剛開的空 pane 要關掉")
	}
	for _, c := range closed {
		if c["pane_id"] == "pane-alive" {
			t.Fatal("占用者不能被關")
		}
	}
}

func TestANameTakenByAnAgentOnAnotherTerminalFailsAndLeavesItAlone(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("alfa", "claude")
	name := e.AgentName("proj", bot.ID)
	e.sw.herdr.occupy(name, "pane-other", "term-9", "claude", "x-session")
	endedRun(e, bot, "pane-alive", "term-1", "parent-session", name, nil)
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "agent_name_taken", Message: "taken"}
	_, err := e.svc.StartBot(context.Background(), bot.ID)
	if err == nil || !strings.Contains(fmt.Sprint(lcBody(err)), "pane-other") {
		t.Fatal("錯誤要講清楚是哪個 pane 占著", err)
	}
	for _, c := range e.sw.herdr.callsTo("pane.close") {
		if c["pane_id"] == "pane-other" {
			t.Fatal("占用者不能被關")
		}
	}
}

func TestAChangedSettingIsNotSilentlyReattachedToTheOldProcess(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("alfa", "claude")
	name := e.AgentName("proj", bot.ID)
	e.sw.herdr.occupy(name, "pane-alive", "term-1", "claude", "child-session")
	endedRun(e, bot, "pane-alive", "term-1", "parent-session", name, sp("max"))
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "agent_name_taken", Message: "taken"}
	if _, err := e.svc.StartBot(context.Background(), bot.ID); err == nil {
		t.Fatal("設定有變（effort 不同）：不接回舊行程")
	}
	for _, c := range e.sw.herdr.callsTo("pane.close") {
		if c["pane_id"] == "pane-alive" {
			t.Fatal("占用者不能被關")
		}
	}
}

func TestAPaneThatIsNotAShellYetIsRetriedAndAPaneThatNeverIsFails(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("alfa", "claude")
	e.sw.herdr.failNext["agent.start"] = &herdr.HerdrError{Code: "agent_pane_busy", Message: "busy"}
	done := make(chan error, 1)
	go func() {
		_, err := e.svc.StartBot(context.Background(), bot.ID)
		done <- err
	}()
	clock := e.svc.d.Clock.(*portstest.FakeClock)
	clock.BlockUntilWaiters(1)
	clock.Advance(300 * time.Millisecond)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(e.sw.herdr.callsTo("agent.start")) != 2 {
		t.Fatal(e.sw.herdr.methods())
	}
}

func TestAPaneThatNeverBecomesAShellFailsAfterTenTries(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("alfa", "claude")
	e.sw.herdr.alwaysFail = map[string]error{"agent.start": &herdr.HerdrError{Code: "x", Message: "pane is not an available shell"}}
	done := make(chan error, 1)
	go func() {
		_, err := e.svc.StartBot(context.Background(), bot.ID)
		done <- err
	}()
	clock := e.svc.d.Clock.(*portstest.FakeClock)
	for attempt := 0; attempt < 10; attempt++ {
		clock.BlockUntilWaiters(1)
		clock.Advance(time.Duration(300+200*attempt) * time.Millisecond)
	}
	err := <-done
	if lcKind(err) != ports.LcUpstream || !strings.Contains(err.Error(), "never became an available shell") {
		t.Fatal(err)
	}
	if len(e.sw.herdr.callsTo("agent.start")) != 10 || !slices.Contains(e.sw.herdr.methods(), "pane.close") {
		t.Fatal(e.sw.herdr.methods())
	}
	sameList(t, e.values("SELECT state FROM runs WHERE bot_id=?", bot.ID), []string{"exited"})
}

const agySID = "5e69519d-5998-496d-aa7a-b7df4383520a"

func stoppedRun(e *env, bot string, native *string) {
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at, ended_at) VALUES (?,?,'stopped','idle',?,?,?)",
		db.NewULID(), bot, orNil(native), "2026-10-05T00:00:00Z", "2026-10-05T00:01:00Z")
}

func hasContextLost(e *env, bot string) bool {
	for _, n := range e.systemNotes(e.conv(bot)) {
		if strings.Contains(n, ContextLostPrefix) {
			return true
		}
	}
	return false
}

func TestAnExplicitLoggedOutIdentityFailsClosedInsteadOfFallingBack(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("cc-lock", "claude")
	e.exec("UPDATE bots SET identity='cc-lock' WHERE id=?", bot.ID)
	e.sw.identities["local/cc-lock"] = &ports.IdentityInfo{Name: "cc-lock", Env: map[string]string{}}
	e.sw.loggedOut["local/cc-lock"] = true
	no := false
	e.sw.recheck["local/cc-lock"] = &no
	var refused []string
	e.svc.SetLoginRefused(func(_ context.Context, b db.Bot, run *db.Run) { refused = append(refused, b.ID) })
	_, err := e.svc.StartBot(context.Background(), bot.ID)
	body := lcBody(err)
	if lcKind(err) != ports.LcConflict || body["reason"] != "identity_not_logged_in" || body["identity"] != "cc-lock" || body["host"] != "local" {
		t.Fatal(err)
	}
	if e.activeRun(bot.ID) != nil || len(e.sw.herdr.methods()) != 0 {
		t.Fatal("沒有 run、沒有碰 herdr", e.sw.herdr.methods())
	}
	notes := e.systemNotes(e.conv(bot.ID))
	if len(notes) != 1 || !strings.Contains(notes[0], "cc-lock") || !strings.Contains(notes[0], "沒有登入") {
		t.Fatalf("%q", notes)
	}
	if !slices.Equal(refused, []string{bot.ID}) {
		t.Fatal("a start refused for the login is reported", refused)
	}
}

func TestAStaleLoggedOutCacheDoesNotBlockAStartTheCLIConfirms(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("cc-fresh", "claude")
	e.exec("UPDATE bots SET identity='cc-fresh' WHERE id=?", bot.ID)
	e.sw.identities["local/cc-fresh"] = &ports.IdentityInfo{Name: "cc-fresh", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-fresh"}}
	e.sw.loggedOut["local/cc-fresh"] = true
	yes := true
	e.sw.recheck["local/cc-fresh"] = &yes
	if _, err := e.svc.StartBot(context.Background(), bot.ID); err != nil || e.activeRun(bot.ID) == nil {
		t.Fatal("CLI 重驗說有登入：照常啟動", err)
	}
	sameList(t, e.sw.onboarded, []string{"/home/u/.claude-fresh"})
}

func TestAnUnknownIdentityIsRefusedWithAHint(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("ghost", "claude")
	e.exec("UPDATE bots SET identity='ghost' WHERE id=?", bot.ID)
	_, err := e.svc.StartBot(context.Background(), bot.ID)
	if lcKind(err) != ports.LcConflict || !strings.Contains(fmt.Sprint(lcBody(err)["hint"]), "ghost") {
		t.Fatal(err)
	}
	if !strings.Contains(failureText(err), "ghost") {
		t.Fatal(failureText(err))
	}
}

func TestAResumeNativeStartReopensTheRecordedConversationAndNeverUsesDashC(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("agy-resume", "agy")
	stoppedRun(e, bot.ID, sp(agySID))
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatal(err)
	}
	args := lastStartArgs(e)
	if !slices.Contains(args, "--conversation="+agySID) || slices.Contains(args, "-c") || slices.Contains(args, "--continue") {
		t.Fatal(args)
	}
	sameList(t, e.values("SELECT resume_session_id FROM runs WHERE bot_id=? AND state IN ('starting','running')", bot.ID), []string{agySID})
}

func TestWithoutARecordedConversationAgyStartsFreshWithAVisibleNote(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("agy-fresh", "agy")
	stoppedRun(e, bot.ID, nil)
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatal(err)
	}
	for _, a := range lastStartArgs(e) {
		if a == "-c" || a == "--continue" || strings.HasPrefix(a, "--conversation") {
			t.Fatal(a)
		}
	}
	if !hasContextLost(e, bot.ID) {
		t.Fatal("接不回要留說明")
	}
}

func TestAnArchivedAgyConversationIsNotResumedOptionally(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("agy-archived", "agy")
	stoppedRun(e, bot.ID, sp(agySID))
	e.sw.stdout = "title:\"x\"\narchived: true\n"
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatal(err)
	}
	for _, a := range lastStartArgs(e) {
		if strings.HasPrefix(a, "--conversation") {
			t.Fatal(a)
		}
	}
	if !hasContextLost(e, bot.ID) {
		t.Fatal("封存對話接不回要留說明")
	}
	notes := e.systemNotes(e.conv(bot.ID))
	found := false
	for _, n := range notes {
		if strings.Contains(n, "封存") {
			found = true
		}
	}
	if !found {
		t.Fatal(notes)
	}
}

func TestAnArchivedAgyConversationRefusesARequiredResume(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("agy-archived-req", "agy")
	stoppedRun(e, bot.ID, sp(agySID))
	e.sw.stdout = "archived: true\n"
	_, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true, ResumeRequired: true})
	if lcKind(err) != ports.LcConflict || lcBody(err)["reason"] != "cannot_resume" || lcBody(err)["resume_reason"] != "conversation_archived" {
		t.Fatal(err)
	}
	if e.activeRun(bot.ID) != nil {
		t.Fatal("required resume of an archived conversation must not start")
	}
}

func TestABrandNewBotFirstStartDoesNotWarnContextLost(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("rpa-new", "claude")
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatal(err)
	}
	if hasContextLost(e, bot.ID) || e.count("SELECT COUNT(*) FROM context_lost_notices WHERE bot_id=?", bot.ID) != 0 {
		t.Fatal("全新 bot 第一次啟動不該說接不回")
	}
}

func TestABotWithHistoryButNoSessionStillWarns(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("rpa-old", "claude")
	stoppedRun(e, bot.ID, nil)
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true}); err != nil || !hasContextLost(e, bot.ID) {
		t.Fatal("有過 run 的 bot 接不回就要說", err)
	}
}

func TestABotThatAlreadySpokeButNeverRanStillWarns(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("rpa-spoke", "claude")
	e.exec("INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES (?,?,'user','hi','web',?)", db.NewULID(), e.conv(bot.ID), db.Now())
	if _, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true}); err != nil || !hasContextLost(e, bot.ID) {
		t.Fatal("已有使用者訊息的對話接不回就要說", err)
	}
}

func TestAResumeRequiredStartWithoutASessionIsRefusedBeforeAnyRun(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("must-resume", "claude")
	_, err := e.svc.StartBotWith(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true, ResumeRequired: true})
	if lcKind(err) != ports.LcConflict || lcBody(err)["reason"] != "cannot_resume" || lcBody(err)["resume_reason"] != "no_session_id" {
		t.Fatal(err)
	}
	if e.count("SELECT COUNT(*) FROM runs WHERE bot_id=?", bot.ID) != 0 {
		t.Fatal("no run")
	}
}

func TestTheFirstStartForksTheSourceAndLaterStartsResumeTheirOwnSession(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	source := codexWithSession(e, "fork-src", "sid-src")
	fresh := e.bot("fork-new", "codex")
	e.forkFrom[fresh.ID] = source.ID
	if _, err := e.svc.StartBotWith(ctx, fresh.ID, ports.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	args := lastStartArgs(e)
	if len(args) < 2 || args[0] != "fork" || args[1] != "sid-src" {
		t.Fatal("第一次啟動用 fork <來源 session>", args)
	}
	e.exec("UPDATE runs SET ended_at='2026-09-01T00:02:00Z', native_session_id='sid-own', state='stopped' WHERE bot_id=?", fresh.ID)
	if got, err := e.svc.PendingFork(ctx, fresh); err != nil || got != nil {
		t.Fatal("有自己的 session 就不再 fork 來源", got)
	}
}

func TestAHiredClaudeForksItsBusySourceAndKeepsItsOwnSystemPromptOnEveryStart(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	source, fresh, plain := e.bot("lead", "claude"), e.bot("fork-new", "claude"), e.bot("plain", "claude")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at) VALUES ('src-run',?,'running','working','sid-src','/h/.claude/projects/-w/sid-src.jsonl','2026-09-01T00:00:00Z')", source.ID)
	e.forkFrom[fresh.ID] = source.ID
	if _, err := e.svc.StartBotWith(ctx, fresh.ID, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(lastStartArgs(e), " ")
	for _, want := range []string{"--resume sid-src --fork-session", "--system-prompt-snapshot off"} {
		if strings.Count(args, want) != 1 {
			t.Fatalf("%q missing %q", args, want)
		}
	}
	if strings.Contains(args, "--session-id") {
		t.Fatal(args)
	}
	if e.count("SELECT COUNT(*) FROM runs WHERE id='src-run' AND state='running' AND agent_status='working' AND native_session_id='sid-src'") != 1 {
		t.Fatal("the busy source must be left alone")
	}
	e.exec("UPDATE runs SET ended_at='2026-09-01T00:02:00Z', native_session_id='sid-own', transcript_path='/h/.claude/projects/-w/sid-own.jsonl', state='stopped' WHERE bot_id=?", fresh.ID)
	if _, err := e.svc.StartBotWith(ctx, fresh.ID, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatal(err)
	}
	args = strings.Join(lastStartArgs(e), " ")
	if !strings.Contains(args, "--resume sid-own") || strings.Contains(args, "sid-src") || strings.Contains(args, "--fork-session") || !strings.Contains(args, "--system-prompt-snapshot off") {
		t.Fatal(args)
	}
	if _, err := e.svc.StartBotWith(ctx, plain.ID, ports.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	if args = strings.Join(lastStartArgs(e), " "); strings.Contains(args, "--system-prompt-snapshot") {
		t.Fatal("only forks opt out of the recorded prompt", args)
	}
}

func TestStartRefusesAChildADefaultSessionBotAndASecondRun(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	child := e.bot("child", "claude")
	e.exec("UPDATE bots SET managed_by='child' WHERE id=?", child.ID)
	if _, err := e.svc.StartBot(ctx, child.ID); lcKind(err) != ports.LcConflict {
		t.Fatal(err)
	}
	bot := e.bot("alfa", "claude")
	if _, err := e.svc.StartBot(ctx, bot.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.StartBot(ctx, bot.ID); lcKind(err) != ports.LcConflict || lcBody(err)["run_id"] != e.activeRun(bot.ID).ID {
		t.Fatal("active run already exists", err)
	}
	if _, err := e.svc.StartBot(ctx, "nope"); lcKind(err) != ports.LcNotFound {
		t.Fatal(err)
	}
}

func TestADisabledKindIsRefusedBeforeAnything(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("off", "codex")
	e.exec("INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES ('local','codex',1,'t')")
	_, err := e.svc.StartBot(context.Background(), bot.ID)
	if lcKind(err) != ports.LcConflict || lcBody(err)["reason"] != "kind_disabled" {
		t.Fatal(err)
	}
}

func TestAPriorBusyRunArmsTheResumeNudgeOnceTheStartLands(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("nudge", "claude")
	busy := "working"
	e.sw.priorBusy = &busy
	run, err := e.svc.StartBot(context.Background(), bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	sameList(t, e.sw.nudgeArmed, []string{run + ":working"})
}

func TestResolveHostIdentityDetectsOnlyWhenColdAndSaysWhyItFailed(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, "")
	e.sw.identities["h/cc0"] = &ports.IdentityInfo{Name: "cc0"}
	if i, err := e.svc.resolveHostIdentity(ctx, "h", "cc0"); err != nil || i.Name != "cc0" || e.sw.detectCalls != 0 {
		t.Fatal("cached identity returns without redetect", i, err)
	}
	e.sw.afterDetect = map[string]*ports.IdentityInfo{"h/cc1": {Name: "cc1"}}
	if i, err := e.svc.resolveHostIdentity(ctx, "h", "cc1"); err != nil || i.Name != "cc1" || e.sw.detectCalls != 1 {
		t.Fatal("cold start triggers detect", i, err)
	}
	e.sw.detectErr = errors.New("ssh timeout")
	_, err := e.svc.resolveHostIdentity(ctx, "h", "cc9")
	if lcKind(err) != ports.LcUpstream || !strings.Contains(err.Error(), "尚在偵測中") || !strings.Contains(err.Error(), "ssh timeout") {
		t.Fatal(err)
	}
	e.sw.detectErr = nil
	if _, err := e.svc.resolveHostIdentity(ctx, "h", "cc9"); lcBody(err)["reason"] != "identity is not known on this host" {
		t.Fatal(err)
	}
}

func TestTheTidyUpClosesAnEmptyTabAndOnlyAnEmptyOne(t *testing.T) {
	h := newFakeHerdr()
	ws, _, _ := h.WorkspaceCreate("/tmp/p", "proj", map[string]any{})
	alone, _ := acquireRunPane(h, ws.WorkspaceID, "/tmp/p", "alfa", map[string]any{}, nil)
	busy, _ := acquireRunPane(h, ws.WorkspaceID, "/tmp/p", "bravo", map[string]any{}, nil)
	has := func(tab string) bool {
		for _, x := range h.tabsIn(ws.WorkspaceID) {
			if x.id == tab {
				return true
			}
		}
		return false
	}
	CloseTabIfEmpty(h, ws.WorkspaceID, busy.TabID)
	if !has(busy.TabID) {
		t.Fatal("busy tab kept")
	}
	_ = h.PaneClose(alone.PaneID)
	CloseTabIfEmpty(h, ws.WorkspaceID, alone.TabID)
	if has(alone.TabID) {
		t.Fatal("empty tab closed")
	}
	CloseTabIfEmpty(h, ws.WorkspaceID, alone.TabID)
	if !has(busy.TabID) {
		t.Fatal("busy tab still kept")
	}
}

func TestARunInsertThatHitsTheActiveRunIndexAndOverrunsTheBudgetIsStillAConflict(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("overrun", "claude")
	e.sw.beforeInsert = func() {
		e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('rival', ?, 'running', 'idle', 't')", bot.ID)
	}
	var overran atomic.Bool
	ctx := db.WithWriteTxExpiry(context.Background(), &db.WriteTxExpiry{After: func(err error) bool {
		hit := db.SQLiteCode(err) == 19
		overran.Store(overran.Load() || hit)
		return hit
	}})
	_, err := e.svc.StartBot(ctx, bot.ID)
	if !overran.Load() || lcKind(err) != ports.LcConflict || lcBody(err)["run_id"] != "rival" {
		t.Fatal("the unique-index conflict is still visible through the budget error (Rust has no budget and returns 409):", err)
	}
}

func TestResumeRejectsPreservedRecordedPath(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("excluded", "claude")
	stoppedRun(e, bot.ID, sp("sid"))
	e.exec("UPDATE runs SET transcript_path=? WHERE bot_id=?", "/cfg/projects/child.preserved-01ARZ3NDEKTSV4RRFFQ69G5FAV/sid.jsonl", bot.ID)
	plan, failure, err := e.svc.NativeResumePlan(context.Background(), bot, "local", false, nil)
	if err != nil || plan != nil || failure == nil || failure.Reason != "transcript_missing" {
		t.Fatal(plan, failure, err)
	}
}

func TestResumeAcceptsOrdinaryPreservedSubstring(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("ordinary", "claude")
	stoppedRun(e, bot.ID, sp("sid"))
	e.exec("UPDATE runs SET transcript_path=? WHERE bot_id=?", "/cfg.preserved-work/projects/child/sid.jsonl", bot.ID)
	plan, failure, err := e.svc.NativeResumePlan(context.Background(), bot, "local", false, nil)
	if err != nil || plan == nil || failure != nil || plan.SessionID != "sid" {
		t.Fatal(plan, failure, err)
	}
}

func TestAForkedCodexSessionThatCannotBeRecordedIsLoggedAndTheStartStillLands(t *testing.T) {
	e := newEnv(t, "CREATE TRIGGER refuse_fork_session BEFORE UPDATE OF native_session_id ON runs WHEN NEW.native_session_id='sid-fork' BEGIN SELECT RAISE(ABORT, 'refused fork session'); END;")
	ctx := context.Background()
	source := codexWithSession(e, "fork-src", "sid-src")
	fresh := e.bot("fork-new", "codex")
	e.forkFrom[fresh.ID] = source.ID
	e.sw.herdr.onWait = func() {
		e.sw.herdr.mu.Lock()
		defer e.sw.herdr.mu.Unlock()
		e.sw.herdr.agents[len(e.sw.herdr.agents)-1].session = "sid-fork"
	}
	var logs strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	if _, err := e.svc.StartBotWith(ctx, fresh.ID, ports.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	if run := e.activeRun(fresh.ID); run == nil || run.State != "running" || run.NativeSessionID != nil {
		t.Fatal("寫不進 fork session 不擋啟動", run)
	}
	out := logs.String()
	if !strings.Contains(out, "the forked codex session could not be recorded on its run") || !strings.Contains(out, "sid-fork") || !strings.Contains(out, "refused fork session") {
		t.Fatal("寫 fork session 失敗要留 log", out)
	}
}

func TestAStartRecordsTheModelItLaunchedWith(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("alfa", "claude")
	e.exec("UPDATE bots SET model='opus' WHERE id=?", bot.ID)
	if _, err := e.svc.StartBot(context.Background(), bot.ID); err != nil {
		t.Fatal(err)
	}
	unset := e.bot("bravo", "claude")
	if _, err := e.svc.StartBot(context.Background(), unset.ID); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE bots SET model='sonnet' WHERE id=?", bot.ID)
	if got := e.strings("SELECT launch_model FROM runs WHERE bot_id=?", bot.ID); len(got) != 1 || got[0] == nil || *got[0] != "opus" {
		t.Fatalf("launch_model = %v, want opus", got)
	}
	if got := e.strings("SELECT launch_model FROM runs WHERE bot_id=?", unset.ID); len(got) != 1 || got[0] == nil || *got[0] != "" {
		t.Fatalf("a bot without a model must record an empty launch model, got %v", got)
	}
}

func TestWorkspaceClosedWhenRecordingOnProjectFails(t *testing.T) {
	e := newEnv(t, "CREATE TRIGGER refuse_project_workspace BEFORE UPDATE OF workspace_id ON projects BEGIN SELECT RAISE(ABORT, 'refused project workspace'); END;")
	bot := e.bot("ws-leak", "claude")
	_, err := e.svc.StartBot(context.Background(), bot.ID)
	if err == nil {
		t.Fatal("start must fail when recording workspace on project fails")
	}
	created := e.sw.herdr.callsTo("workspace.create")
	if len(created) != 1 {
		t.Fatalf("workspace.create calls = %d, want 1", len(created))
	}
	closed := e.sw.herdr.callsTo("workspace.close")
	if len(closed) != 1 {
		t.Fatalf("workspace.close calls = %d, want 1", len(closed))
	}
	wsID, _ := closed[0]["workspace_id"].(string)
	if wsID == "" || len(e.sw.herdr.tabsIn(wsID)) != 0 {
		t.Fatalf("closed workspace %q still has tabs: %+v", wsID, e.sw.herdr.tabsIn(wsID))
	}
}

func TestExplicitForkUsesReservedRunID(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("reserved", "codex")
	ctx, planned := ReserveForkRun(context.Background())
	sid := "sid-base"
	got, err := e.svc.StartBotWith(ctx, bot.ID, ports.StartOpts{ForkSession: &sid, ForkSourceBot: &bot.ID})
	if err != nil || got != planned {
		t.Fatalf("got %q, %v, want %q", got, err, planned)
	}
}
