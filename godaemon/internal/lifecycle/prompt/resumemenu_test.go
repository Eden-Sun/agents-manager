package prompt

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const idleScreen = "✻ Sautéed for 15m 9s · done 2:18 PM\n\n❯ /effort max\n  ⎿  Set effort level to max (this session only): Maximum capability with deepest reasoning.\n     May use excessive tokens resulting in long response times or overthinking. Use sparingly\n     for the hardest tasks.\n                                                                              615330 tokens\n─────────────────────────────────────────────────────────────────────────────────────────────\n❯\n─────────────────────────────────────────────────────────────────────────────────────────────\n  user. | web | OP5 61% | 5h:53%(rst 2h 35m) | 7d:95%(rst 6d 21h) | F5:100%\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents\n"

func actualMenu(t *testing.T) string { return fixture(t, "claude-2.1.304-cold-resume.txt") }
func syntheticMenu(t *testing.T) string {
	return fixture(t, "claude-2.1.304-cold-resume-unsent-synthetic.txt")
}

func syntheticOnResume(t *testing.T) string {
	s := syntheticMenu(t)
	moved := strings.Replace(s, "    Resume\n  ❯ Start a new conversation", "  ❯ Resume\n    Start a new conversation", 1)
	if moved == s {
		t.Fatal("fixture did not change")
	}
	if c, ok := tuiprompts.ColdResumeChoice(moved); !ok || c != tuiprompts.ResumeResume {
		t.Fatal("moved cursor not on Resume")
	}
	return moved
}

type menuEnv struct {
	store  *db.CoreStore
	clock  *autoClock
	hosts  *fakeHosts
	runs   *fakeRuns
	client *fakeClient
	menu   *ResumeMenu
	run    db.Run
	bot    db.Bot
}

func sessionAgent(session string) *herdr.AgentInfo {
	raw, _ := json.Marshal(map[string]string{"kind": "id", "value": session})
	return &herdr.AgentInfo{PaneID: "pane", AgentSession: raw}
}

func newMenuEnv(t *testing.T, screenText string) *menuEnv {
	t.Helper()
	store := newStore(t, `INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, native_session_id, resume_session_id, started_at) VALUES ('r','b','running','idle','pane','test','sess-1','sess-1','2026-01-01T00:00:00.000Z');`)
	clock := &autoClock{}
	hosts := &fakeHosts{}
	client := &fakeClient{fence: ports.HostFence{HostID: "local"}, screen: screenText, agent: sessionAgent("sess-1")}
	client.onEnter = func(s string) string {
		if _, ok := tuiprompts.ColdResumeChoice(s); ok {
			return idleScreen
		}
		return s
	}
	runs := &fakeRuns{client: client}
	m, err := NewResumeMenu(ResumeMenuDeps{Store: store, Clock: clock, Hosts: hosts, Runs: runs, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	return &menuEnv{store: store, clock: clock, hosts: hosts, runs: runs, client: client, menu: m, run: fetchRun(t, store, "r"), bot: fetchBot(t, store, "b")}
}

func (e *menuEnv) pendingAt(t *testing.T, at time.Duration) (bool, error) {
	t.Helper()
	e.clock.Set(at)
	return e.menu.AcceptOn(testCtx, e.run, e.client)
}

func isPending(err error) bool { return errors.Is(err, ErrColdResumePending) }

func (e *menuEnv) keepObservingPending(t *testing.T, from time.Duration, throughSecs int) {
	t.Helper()
	for elapsed := 10; elapsed < throughSecs; elapsed += 10 {
		if _, err := e.pendingAt(t, from+time.Duration(elapsed)*time.Second); !isPending(err) {
			t.Fatalf("at +%ds: %v", elapsed, err)
		}
	}
	if _, err := e.pendingAt(t, from+time.Duration(throughSecs)*time.Second); !isPending(err) {
		t.Fatalf("at +%ds: %v", throughSecs, err)
	}
}

func (e *menuEnv) alertCount(t *testing.T) int64 {
	return scalarInt(t, e.store, "SELECT COUNT(*) FROM supervisor_inbox WHERE event_key=? AND kind='ops_alert'", "ops_alert:daemon:claude_cold_resume_stuck:"+e.run.ID)
}

func TestColdResumeActualIsNotReadyAnErrorAReplyOrAHumanQuestion(t *testing.T) {
	t.Parallel()
	actual := actualMenu(t)
	c, ok := tuiprompts.ColdResumeChoice(actual)
	eq(t, ok && c == tuiprompts.ResumeResume, true)
	for _, reported := range []herdr.AgentStatus{herdr.StatusIdle, herdr.StatusBlocked} {
		eq(t, StartupStatus("claude", actual, reported), herdr.StatusUnknown)
	}
	eq(t, delivery.Recognizers{}.BoxState("claude", actual), composer.BoxUnready)
	_, clean := screen.CleanScreen("claude", actual)
	eq(t, clean, false)
	_, apiErr := classify.APIErrorLine(actual)
	eq(t, apiErr, false)
	eq(t, tuiprompts.AwaitsMenuChoice(actual), false)
	_, perm := tuiprompts.PermissionPrompt(actual)
	eq(t, perm, false)
}

func TestColdResumeSyntheticUnsentIsRecognizedWithoutNumberedOptions(t *testing.T) {
	t.Parallel()
	synthetic := syntheticMenu(t)
	c, ok := tuiprompts.ColdResumeChoice(synthetic)
	eq(t, ok && c == tuiprompts.ResumeNewConversation, true)
	eq(t, strings.Contains(synthetic, "Your unsent message will still be there after you answer"), true)
	eq(t, StartupStatus("claude", synthetic, herdr.StatusIdle), herdr.StatusUnknown)
	eq(t, delivery.Recognizers{}.BoxState("claude", synthetic), composer.BoxUnready)
	_, apiErr := classify.APIErrorLine(synthetic)
	eq(t, apiErr, false)
	eq(t, tuiprompts.AwaitsMenuChoice(synthetic), false)
}

func TestColdResumeOtherResumeScreensAndIncompleteDialogsNeverAuthorizeKeys(t *testing.T) {
	t.Parallel()
	actual := actualMenu(t)
	for _, s := range []string{
		"Resume",
		"❯ Resume\n  Start a new conversation\nEnter to confirm",
		"Resume this conversation?\n❯ Resume\nStart a new conversation",
		strings.ReplaceAll(actual, "of your 5-hour usage limit", "of the cost"),
		strings.ReplaceAll(actual, "1. Resume", "1. Retry"),
		strings.ReplaceAll(actual, "Start a new conversation", "Cancel"),
		actual + "\n────────────────\n❯\n────────────────\n",
		actual + "\n● This is just a quoted example.\n",
		actual + "\n────────────────\n❯ a user's draft\n────────────────\n",
	} {
		if _, ok := tuiprompts.ColdResumeChoice(s); ok {
			t.Fatalf("authorized: %q", s)
		}
	}
}

func TestColdResumeSyntheticAllOfLimitAndWrappedWarningAreSupported(t *testing.T) {
	t.Parallel()
	synthetic := syntheticMenu(t)
	all := strings.ReplaceAll(synthetic, "about 10%", "all")
	c, ok := tuiprompts.ColdResumeChoice(all)
	eq(t, ok && c == tuiprompts.ResumeNewConversation, true)
	wrapped := strings.ReplaceAll(synthetic, "of your 5-hour usage limit", "of your\n  5-hour usage limit")
	c, ok = tuiprompts.ColdResumeChoice(wrapped)
	eq(t, ok && c == tuiprompts.ResumeNewConversation, true)
	eq(t, StartupStatus("codex", actualMenu(t), herdr.StatusIdle), herdr.StatusIdle)
}

func TestColdResumeWarnTableWritesEachReasonOncePerRun(t *testing.T) {
	t.Parallel()
	g := giveUps{}
	var t0 ports.MonoTime
	eq(t, g.firstTime("run-a", reasonCursorNotOnResume, t0), true)
	eq(t, g.firstTime("run-a", reasonCursorNotOnResume, t0), false, "同一原因不重複寫")
	eq(t, g.firstTime("run-b", reasonCursorNotOnResume, t0), true, "別的 run 各自計")
	eq(t, g.firstTime("run-a", reasonScreenChanged, t0), true, "原因變了才再寫")
	eq(t, g.firstTime("run-a", reasonScreenChanged, t0), false)
	eq(t, g.firstTime("run-a", reasonCursorNotOnResume, t0), false, "A→B→A")
	eq(t, g.firstTime("run-a", reasonScreenChanged, t0), false, "A→B→A→B")
}

func TestColdResumeWarnTableEvictsTheOldestEntryAtTheCap(t *testing.T) {
	t.Parallel()
	g := giveUps{}
	at := func(i int) ports.MonoTime { return ports.MonoTime(time.Duration(i) * time.Second) }
	for i := range giveUpCap {
		eq(t, g.firstTime("run-"+itoa(i), reasonStillShown, at(i)), true)
	}
	eq(t, len(g), giveUpCap)
	eq(t, g.firstTime("run-new", reasonStillShown, at(giveUpCap)), true)
	eq(t, len(g), giveUpCap, "不超過上限")
	_, has0 := g[giveUpKey{"run-0", reasonStillShown}]
	_, has1 := g[giveUpKey{"run-1", reasonStillShown}]
	_, hasNew := g[giveUpKey{"run-new", reasonStillShown}]
	eq(t, has0, false, "插入時間最舊的被淘汰")
	eq(t, has1 && hasNew, true)
	eq(t, g.firstTime("run-0", reasonStillShown, at(giveUpCap+1)), true)
}

func TestColdResumeWarnTableEntryExpiresAfterTheTTLAndWarnsAgain(t *testing.T) {
	t.Parallel()
	g := giveUps{}
	var t0 ports.MonoTime
	eq(t, g.firstTime("run-a", reasonCursorNotOnResume, t0), true)
	eq(t, g.firstTime("run-a", reasonCursorNotOnResume, t0+ports.MonoTime(giveUpTTL)), false, "剛好 TTL 還算有效")
	later := t0 + ports.MonoTime(giveUpTTL+time.Second)
	eq(t, g.firstTime("run-a", reasonCursorNotOnResume, later), true)
	eq(t, len(g), 1)
	eq(t, g.firstTime("run-a", reasonCursorNotOnResume, later+ports.MonoTime(time.Second)), false)
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}

func TestColdResumeStartHandlesActualMenuBeforeReady(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	exec(t, e.store, "UPDATE runs SET state='starting' WHERE id='r'")
	eq(t, e.menu.AfterStart(testCtx, "claude", "r", herdr.StatusIdle, nil), herdr.StatusIdle)
	eq(t, e.client.keyCount(), 1)
	eq(t, e.client.keys[0][0], "enter")
	eq(t, len(e.client.texts), 0, "警告關閉前不能打字")
	eq(t, fetchRun(t, e.store, "r").ResumeOutcome == nil, true, "按 Resume 不等於 SessionStart 已驗證")
	eq(t, WantsNudge("claude", true, nil), false)
}

func TestColdResumeStartDoesNotTrustTheEmptyFrameBeforeTheWarning(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, idleScreen)
	actual := actualMenu(t)
	armed := false
	e.menu.onStartEmptyRead = func(string) {
		if !armed {
			armed = true
			e.client.setScreen(actual)
		}
	}
	eq(t, e.menu.AfterStart(testCtx, "claude", "r", herdr.StatusIdle, nil), herdr.StatusIdle)
	eq(t, e.client.screen, idleScreen)
	eq(t, e.client.keyCount(), 1)
}

func TestColdResumeStaleRunNeverSendsAKey(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	e.menu.beforeKey = func(string) { exec(t, e.store, "UPDATE runs SET state='exited' WHERE id='r'") }
	_, err := e.menu.AcceptIfShown(testCtx, e.run)
	eq(t, err != nil, true)
	eq(t, e.client.keyCount(), 0)
}

func TestColdResumeAgentReadFailureNeverSendsAKeyEvenWithoutAnExpectedSession(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	exec(t, e.store, "UPDATE runs SET native_session_id=NULL, resume_session_id=NULL WHERE id='r'")
	e.run = fetchRun(t, e.store, "r")
	e.client.agentErr = errors.New("agent.get refused")
	_, err := e.menu.AcceptIfShown(testCtx, e.run)
	eq(t, err != nil, true)
	eq(t, e.client.keyCount(), 0)
}

func TestColdResumeStartChecksTheMenuEvenAfterSessionStartClearedTheMarker(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	exec(t, e.store, "UPDATE runs SET resume_outcome='verified', resume_session_id=NULL WHERE id='r'")
	eq(t, e.menu.AfterStart(testCtx, "claude", "r", herdr.StatusBlocked, nil), herdr.StatusIdle)
	eq(t, e.client.keyCount(), 1)
	after := fetchRun(t, e.store, "r")
	eq(t, str(after.NativeSessionID), "sess-1")
	eq(t, str(after.ResumeOutcome), "verified")
}

func TestColdResumeChangedHostGenerationNeverSendsAKey(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	e.menu.beforeKey = func(string) { e.hosts.bump() }
	_, err := e.menu.AcceptIfShown(testCtx, e.run)
	eq(t, err != nil, true)
	eq(t, e.client.keyCount(), 0)
}

func TestColdResumeChangedScreenNeverSendsAKey(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	e.menu.beforeKey = func(string) {
		e.client.setScreen(strings.Replace(idleScreen, "\n❯\n", "\n❯ a user's draft\n", 1))
	}
	_, err := e.menu.AcceptIfShown(testCtx, e.run)
	eq(t, err != nil, true)
	eq(t, e.client.keyCount(), 0)
}

func TestColdResumeAcceptsWhenHerdrReportsRevisionZero(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	ok, err := e.menu.AcceptIfShown(testCtx, e.run)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	eq(t, e.client.keyCount(), 1)
	eq(t, e.client.keys[0][0], "enter")
	eq(t, e.client.screen, idleScreen)
}

func TestColdResumeStartAcceptsWhenHerdrReportsRevisionZero(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	eq(t, e.menu.AfterStart(testCtx, "claude", "r", herdr.StatusIdle, nil), herdr.StatusIdle)
	eq(t, e.client.keyCount(), 1)
}

func TestColdResumeRevisionZeroWithChangedTextBetweenReadsNeverSendsAKey(t *testing.T) {
	t.Parallel()
	actual := actualMenu(t)
	e := newMenuEnv(t, actual)
	e.menu.beforeKey = func(string) {
		e.client.setScreen(strings.ReplaceAll(actual, "2h and is 1m tokens", "3h and is 1m tokens"))
	}
	_, err := e.menu.AcceptIfShown(testCtx, e.run)
	eq(t, err != nil, true)
	eq(t, e.client.keyCount(), 0)
}

func TestColdResumeBlockedMenuRaceIsRetryableNotAQuestionForTheUser(t *testing.T) {
	t.Parallel()
	actual := actualMenu(t)
	e := newMenuEnv(t, actual)
	e.menu.beforeKey = func(string) { e.client.setScreen(strings.ReplaceAll(actual, "about 10%", "about 11%")) }
	_, err := e.menu.AcceptIfShown(testCtx, e.run)
	eq(t, isPending(err), true)
	eq(t, e.client.keyCount(), 0)
	eq(t, len(e.client.texts), 0)
}

func TestColdResumeCursorNotOnResumeNeverSendsAKeyOrMovesTheCursor(t *testing.T) {
	t.Parallel()
	actual := actualMenu(t)
	unfocused := strings.Replace(actual, "  ❯ 1. Resume", "    1. Resume", 1)
	if unfocused == actual {
		t.Fatal("fixture unchanged")
	}
	for _, c := range []struct{ name, menu string }{{"on_new", syntheticMenu(t)}, {"unfocused", unfocused}} {
		e := newMenuEnv(t, c.menu)
		_, err := e.menu.AcceptIfShown(testCtx, e.run)
		eq(t, isPending(err), true, c.name)
		eq(t, e.client.keyCount(), 0, c.name)
		eq(t, e.client.screen, c.menu, c.name)
	}
}

func TestColdResumeAlertWaitsSixtySecondsDedupesAndOmitsScreenAndSession(t *testing.T) {
	t.Parallel()
	synthetic := syntheticMenu(t)
	e := newMenuEnv(t, synthetic)
	if _, err := e.pendingAt(t, 0); !isPending(err) {
		t.Fatal(err)
	}
	e.keepObservingPending(t, 0, 59)
	eq(t, e.alertCount(t), int64(0), "短暫 pending 不通知")
	if _, err := e.pendingAt(t, PendingAlertAfter); !isPending(err) {
		t.Fatal(err)
	}
	if _, err := e.pendingAt(t, PendingAlertAfter+time.Second); !isPending(err) {
		t.Fatal(err)
	}
	eq(t, e.alertCount(t), int64(1), "同一 run 重試只入列一次")
	payload := scalarString(t, e.store, "SELECT payload_json FROM supervisor_inbox WHERE event_key=?", "ops_alert:daemon:claude_cold_resume_stuck:r")
	eq(t, strings.Contains(payload, "sess-1"), false)
	eq(t, strings.Contains(payload, "Resume this conversation?"), false)
	eq(t, strings.Contains(payload, "to_role"), false, "一般 bot 的 alert 預設給巡檢")
	eq(t, e.client.keyCount(), 0)
}

func TestColdResumeAlertTimerResetsWhenMenuDisappears(t *testing.T) {
	t.Parallel()
	synthetic := syntheticMenu(t)
	e := newMenuEnv(t, synthetic)
	if _, err := e.pendingAt(t, 0); err == nil {
		t.Fatal("want pending")
	}
	e.client.setScreen(idleScreen)
	ok, err := e.pendingAt(t, 30*time.Second)
	eq(t, ok == false && err == nil, true)
	e.client.setScreen(synthetic)
	if _, err := e.pendingAt(t, 60*time.Second); err == nil {
		t.Fatal("want pending")
	}
	e.keepObservingPending(t, 60*time.Second, 59)
	eq(t, e.alertCount(t), int64(0), "消失後重新出現要重新累積 60 秒")
	if _, err := e.pendingAt(t, 120*time.Second); err == nil {
		t.Fatal("want pending")
	}
	eq(t, e.alertCount(t), int64(1))
}

func TestColdResumeAlertTimerResetsAfterASecondPaneReadError(t *testing.T) {
	t.Parallel()
	synthetic := syntheticMenu(t)
	e := newMenuEnv(t, synthetic)
	if _, err := e.pendingAt(t, 0); err == nil {
		t.Fatal("want pending")
	}
	e.client.setScreen(syntheticOnResume(t))
	e.client.onEnter = nil
	e.client.mu.Lock()
	e.client.failReads = map[int]bool{e.client.reads + 2: true}
	e.client.mu.Unlock()
	if _, err := e.pendingAt(t, 20*time.Second); err == nil {
		t.Fatal("want error")
	}
	eq(t, e.alertCount(t), int64(0))
	eq(t, e.client.keyCount(), 0, "第二次讀取失敗前不可按鍵")
	e.client.setScreen(synthetic)
	restarted := 60 * time.Second
	if _, err := e.pendingAt(t, restarted); err == nil {
		t.Fatal("want pending")
	}
	e.keepObservingPending(t, restarted, int(PendingAlertAfter/time.Second)-1)
	eq(t, e.alertCount(t), int64(0), "讀取錯誤後不可沿用中斷前的時間")
	if _, err := e.pendingAt(t, restarted+PendingAlertAfter); err == nil {
		t.Fatal("want pending")
	}
	eq(t, e.alertCount(t), int64(1))
}

func TestColdResumeAlertRestartsAfterAnObservationGap(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, syntheticMenu(t))
	if _, err := e.pendingAt(t, 0); err == nil {
		t.Fatal("want pending")
	}
	restarted := PendingObservationGap + time.Second
	if _, err := e.pendingAt(t, restarted); err == nil {
		t.Fatal("want pending")
	}
	e.keepObservingPending(t, restarted, int(PendingAlertAfter/time.Second)-1)
	eq(t, e.alertCount(t), int64(0), "超過觀測間隔後從這次重新累積")
	if _, err := e.pendingAt(t, restarted+PendingAlertAfter); err == nil {
		t.Fatal("want pending")
	}
	eq(t, e.alertCount(t), int64(1))
}

func TestColdResumeAlertForPatrolRoutesToResponder(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, syntheticMenu(t))
	exec(t, e.store, "INSERT INTO supervisors (id, bot_id, project_id, cwd, created_at, updated_at) VALUES ('s','b','p','/tmp','t','t')")
	if _, err := e.pendingAt(t, 0); err == nil {
		t.Fatal("want pending")
	}
	e.keepObservingPending(t, 0, int(PendingAlertAfter/time.Second))
	payload := scalarString(t, e.store, "SELECT payload_json FROM supervisor_inbox WHERE event_key=?", "ops_alert:daemon:claude_cold_resume_stuck:r")
	var body map[string]any
	if err := json.Unmarshal([]byte(payload), &body); err != nil {
		t.Fatal(err)
	}
	eq(t, body["to_role"], any("responder"))
}

func TestColdResumeGiveUpSurvivesRepeatedWarnings(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, syntheticMenu(t))
	for range 3 {
		_, err := e.menu.AcceptIfShown(testCtx, e.run)
		eq(t, isPending(err), true)
	}
	eq(t, e.client.keyCount(), 0)
}

func TestColdResumeStillShownAfterEnterGivesUpWithoutASecondKey(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	e.client.onEnter = nil
	_, err := e.menu.AcceptIfShown(testCtx, e.run)
	eq(t, isPending(err), true)
	eq(t, e.client.keyCount(), 1)
}

func TestColdResumeAcceptMarksTheRunIdleOnceTheComposerIsEmpty(t *testing.T) {
	t.Parallel()
	e := newMenuEnv(t, actualMenu(t))
	exec(t, e.store, "UPDATE runs SET agent_status='blocked' WHERE id='r'")
	ok, err := e.menu.AcceptIfShown(testCtx, e.run)
	eq(t, ok && err == nil, true)
	eq(t, fetchRun(t, e.store, "r").AgentStatus, "idle")
}

func TestColdResumeSQLMatchesTheRustSource(t *testing.T) {
	t.Parallel()
	src := rustSource(t, rustDir+"claude_resume_menu.rs")
	requireSQL(t, src, supervisorRoleExistSQL)
	requireSQL(t, src, coldResumeIdleSQL)
	requireSQL(t, src, `"ops_alert:daemon:claude_cold_resume_stuck:{}"`)
	requireSQL(t, src, coldResumeStuckDetail)
	requireSQL(t, src, coldResumeStuckAction)
	for _, r := range []string{reasonNoPane, reasonReadUntrusted, reasonCursorNotOnResume, reasonAuthorityChanged, reasonScreenChanged, reasonStillShown} {
		requireSQL(t, src, `"`+r+`"`)
	}
}

func TestNewResumeMenuRefusesNilDeps(t *testing.T) {
	t.Parallel()
	_, err := NewResumeMenu(ResumeMenuDeps{})
	eq(t, errors.Is(err, ErrMissingDeps), true)
}
