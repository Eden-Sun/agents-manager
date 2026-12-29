package stuckturns

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", msg, got, want)
	}
}

func ids(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("closed = %v, want %v", got, want)
	}
}

func TestAnEndedRunsIdleTimerIsDropped(t *testing.T) {
	timers := NewIdleTimers()
	now := ports.MonoTime(time.Now().UnixNano())
	timers.Observe("idle-timer-gone", "idle", now)
	timers.Observe("idle-timer-kept", "idle", now)
	timers.RetainRuns([]string{"idle-timer-kept"})
	if _, ok := timers.IdleFor("idle-timer-gone", now); ok {
		t.Fatal("ended run keeps its timer")
	}
	if _, ok := timers.IdleFor("idle-timer-kept", now); !ok {
		t.Fatal("live run lost its timer")
	}
}

func TestABadThresholdFallsBackToFiveMinutes(t *testing.T) {
	s := func(v string) *string { return &v }
	eq(t, ParseIdleMins(nil), 5, "unset")
	eq(t, ParseIdleMins(s("12")), 12, "12")
	eq(t, ParseIdleMins(s(" 3 ")), 3, "padded")
	for _, bad := range []string{"0", "-4", "five", "", "1.5"} {
		eq(t, ParseIdleMins(s(bad)), 5, bad)
	}
}

func TestAClaudeTurnIsProvenOnlyByAnEndTurnAfterOurPrompt(t *testing.T) {
	sent := []string{"部署 6b84fa5"}
	toolResult := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`
	done := strings.Join([]string{
		claudeUser("舊的問題"),
		claudeAssistant("end_turn", textPart("舊的回答")),
		claudeUser("部署 6b84fa5"),
		claudeAssistant("tool_use", textPart("我先看一下")),
		claudeAssistant("tool_use", []any{map[string]any{"type": "tool_use", "name": "Bash"}}),
		toolResult,
		claudeAssistant("end_turn", textPart("部署完成：pid 42894")),
		`{"type":"system","subtype":"stop_hook_summary"}`,
	}, "\n")
	got := ClaudeReplyAfter(done, sent)
	if got == nil || *got != "部署完成：pid 42894" {
		t.Fatalf("done = %v", got)
	}
	interrupted := claudeUser("部署 6b84fa5") + "\n" + claudeAssistant("tool_use", []any{map[string]any{"type": "tool_use", "name": "AskUserQuestion"}})
	if ClaudeReplyAfter(interrupted, sent) != nil {
		t.Fatal("interrupted turn proven")
	}
	onlyOld := strings.Join([]string{claudeUser("舊的問題"), claudeAssistant("end_turn", textPart("舊的回答")), claudeUser("部署 6b84fa5")}, "\n")
	if ClaudeReplyAfter(onlyOld, sent) != nil {
		t.Fatal("old reply proven")
	}
	next := strings.Join([]string{claudeUser("部署 6b84fa5"), claudeUser("另一件事"), claudeAssistant("end_turn", textPart("另一件事的回答"))}, "\n")
	if ClaudeReplyAfter(next, sent) != nil {
		t.Fatal("next turn's reply proven")
	}
	if ClaudeReplyAfter(done, []string{"沒送過"}) != nil {
		t.Fatal("unsent prompt proven")
	}
}

func TestATurnIsStuckOnlyAsLongAsBothTheRunAndTheTurnHaveBeenQuiet(t *testing.T) {
	d := func(v time.Duration) *time.Duration { return &v }
	eq(t, StuckFor(15*minute, d(9*time.Second)), 9*time.Second, "just sent")
	eq(t, StuckFor(6*minute, d(20*minute)), 6*minute, "run recently idle")
	eq(t, StuckFor(15*minute, nil), 0, "unreadable time")
}

func TestACodexTurnIsProvenByTaskCompleteWithAMessage(t *testing.T) {
	user := func(text string) string {
		return `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}}`
	}
	complete := func(m string) string {
		return `{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":` + m + `}}`
	}
	sent := []string{"跑測試"}
	log := strings.Join([]string{user("跑測試"), `{"type":"event_msg","payload":{"type":"token_count"}}`, complete(`"測試全過"`)}, "\n")
	got := CodexReplyAfter(log, sent)
	if got == nil || *got != "測試全過" {
		t.Fatalf("got %v", got)
	}
	if CodexReplyAfter(user("跑測試")+"\n"+complete("null"), sent) != nil {
		t.Fatal("limit hit counted as reply")
	}
	if CodexReplyAfter(user("跑測試"), sent) != nil {
		t.Fatal("no task_complete counted as reply")
	}
}

func TestAStuckTurnDoesNotImportAReplyTheHostRefuses(t *testing.T) {
	e := newEnv(t)
	e.h.allowed = false
	e.writeTranscript(claudeUser("requested prompt"), claudeAssistant("end_turn", textPart("FOREIGN-REPLY-5592")))
	run := e.runRow("r")
	bot := db.Bot{ID: "b", Kind: "claude"}
	if got := e.s.loggedReply(context.Background(), bot, run, []string{"requested prompt"}); got != nil {
		t.Fatalf("foreign transcript imported: %q", *got)
	}
	e.h.allowed = true
	if got := e.s.loggedReply(context.Background(), bot, run, []string{"requested prompt"}); got == nil || *got != "FOREIGN-REPLY-5592" {
		t.Fatalf("allowed transcript = %v", got)
	}
}

func TestABotWhoseLockIsHeldDoesNotStallTheSweepForOtherBots(t *testing.T) {
	e := newEnv(t)
	e.exec(`INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p','other','claude','h2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c2','b2','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r2','b2','running','idle','pane2','test','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES ('t2','c2','r2','web','in_flight','ok','x','2026-01-01T00:00:00.000Z')`)
	e.observeIdle()
	e.s.timers.Observe("r2", "idle", e.clock.MonoNow())
	guard, err := e.locks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Unlock()
	ids(t, e.sweep(nil, 6*minute), "t2")
	eq(t, e.status("t1"), "in_flight", "skipped bot untouched")
}

func TestASweepSkipsManyLockedBotsAndClosesTheUnlockedCandidate(t *testing.T) {
	e := newEnv(t)
	e.exec("DELETE FROM messages WHERE turn_id = 't1'")
	e.exec("DELETE FROM turns WHERE id = 't1'")
	var guards []func()
	for _, name := range []string{"l0", "l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8", "l9", "target"} {
		e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?, 'p', ?, 'claude', ?, 't')", name, name, name)
		e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES (?, ?, 't')", "c-"+name, name)
		e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES (?, ?, 'running', 'idle', ?, 'test', 't')", "r-"+name, name, "pane-"+name)
		e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES (?, ?, ?, 'web', 'in_flight', 'ok', 'x', '2026-01-01T00:00:00.000Z')", "t-"+name, "c-"+name, "r-"+name)
		e.s.timers.Observe("r-"+name, "idle", e.clock.MonoNow())
		if name != "target" {
			g, err := e.locks.LockBot(context.Background(), name)
			if err != nil {
				t.Fatal(err)
			}
			guards = append(guards, g.Unlock)
		}
	}
	defer func() {
		for _, u := range guards {
			u()
		}
	}()
	ids(t, e.sweep(nil, 6*minute), "t-target")
	eq(t, e.status("t-l0"), "in_flight", "busy bot")
	eq(t, e.status("t-target"), "completed_fallback", "target")
}

func TestTheSweepLeavesAHandedOffProjectsTurnAlone(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET handed_off_to = 'agm-host' WHERE id = 'p'")
	e.sweepZero()
	eq(t, e.status("t1"), "in_flight", "handed off")
	e.exec("UPDATE projects SET handed_off_to = NULL WHERE id = 'p'")
	e.sweepZero()
	if e.status("t1") == "in_flight" {
		t.Fatal("not closed after taking back")
	}
}

func (e *env) sweepZero() {
	e.s.SweepAt(context.Background(), nil, e.clock.MonoNow(), 0)
}

func TestATurnLeftOpenByAClosedSessionPausedMenuIsClosedRightAway(t *testing.T) {
	e := newEnv(t)
	id, ok := e.s.CloseAfterSessionPaused(context.Background(), "r", "t1")
	if !ok || id != "t1" {
		t.Fatalf("close = %q %v", id, ok)
	}
	eq(t, e.status("t1"), "completed_fallback", "status")
	notes := e.systemNotes("t1")
	if len(notes) != 1 || !strings.Contains(notes[0], "Session paused") {
		t.Fatalf("notes = %v", notes)
	}
	if _, ok := e.s.CloseAfterSessionPaused(context.Background(), "r", "t1"); ok {
		t.Fatal("closed twice")
	}
	eq(t, len(e.h.flushed), 1, "flushed once")
	eq(t, e.h.flushHeld[0], true, "flushed under the lock")
}

func TestASessionPausedTurnThatResumedIsLeftOpen(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET agent_status = 'working' WHERE id = 'r'")
	if _, ok := e.s.CloseAfterSessionPaused(context.Background(), "r", "t1"); ok {
		t.Fatal("closed a working run")
	}
	eq(t, e.status("t1"), "in_flight", "status")
}

func TestAStaleSessionPausedCloseDoesNotCloseTheNextTurn(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET status = 'completed', completed_at = ? WHERE id = 't1'", db.Now())
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t2','c','r','web','in_flight','ok',?)", db.Now())
	if _, ok := e.s.CloseAfterSessionPaused(context.Background(), "r", "t1"); ok {
		t.Fatal("stale timer closed something")
	}
	eq(t, e.status("t1"), "completed", "t1")
	eq(t, e.status("t2"), "in_flight", "t2")
}

func TestAnIdleRunPastTheThresholdClosesItsTurnAsFallbackWithAReason(t *testing.T) {
	e := newEnv(t)
	e.ageTurn(600)
	e.observeIdle()
	if got := e.sweep(nil, 4*minute); len(got) != 0 {
		t.Fatalf("closed at 4 minutes: %v", got)
	}
	eq(t, e.status("t1"), "in_flight", "before threshold")
	ids(t, e.sweep(nil, 6*minute), "t1")
	eq(t, e.status("t1"), "completed_fallback", "fallback, not failed")
	notes := e.systemNotes("t1")
	if len(notes) != 1 || !strings.Contains(notes[0], "閒置 6 分鐘") || !strings.Contains(notes[0], "reconcile") {
		t.Fatalf("notes = %v", notes)
	}
	eq(t, strings.Join(e.h.emitted, ","), "t1", "turn event")
	eq(t, len(e.h.messages), 1, "message event")
	if got := e.sweep(nil, 20*minute); len(got) != 0 {
		t.Fatalf("closed twice: %v", got)
	}
}

func TestAnEmptyExternalTurnOpenedByCompactionIsClosedWithoutANote(t *testing.T) {
	for _, compacted := range []bool{true, false} {
		e := newEnv(t)
		e.exec("DELETE FROM messages WHERE turn_id = 't1'")
		e.exec("UPDATE turns SET origin='external', delivery='ok', created_at=? WHERE id='t1'", db.IsoIn(-600))
		source := "resume"
		if compacted {
			source = "compact"
		}
		e.hook("SessionStart", db.IsoIn(-300), map[string]any{"source": source})
		e.observeIdle()
		ids(t, e.sweep(nil, 6*minute), "t1")
		eq(t, e.status("t1"), "completed_fallback", "status")
		want := 1
		if compacted {
			want = 0
		}
		eq(t, len(e.systemNotes("t1")), want, "notes")
	}
}

func TestObservationHooksDoNotExtendIdleActivity(t *testing.T) {
	for _, event := range []string{"SessionStart", "StatusLine", "UserPromptSubmit", "Notification"} {
		e := newEnv(t)
		e.hook(event, db.Now(), nil)
		e.ageTurn(600)
		e.observeIdle()
		ids(t, e.sweep(nil, 6*minute), "t1")
	}
}

func TestRecentHookActivityKeepsAnIdleReportedTurnOpen(t *testing.T) {
	e := newEnv(t)
	e.hook("PostToolUse", db.IsoIn(-60), map[string]any{"tool_name": "Bash"})
	e.ageTurn(600)
	e.observeIdle()
	if got := e.sweep(nil, 6*minute); len(got) != 0 {
		t.Fatalf("closed despite recent hook: %v", got)
	}
	eq(t, e.status("t1"), "in_flight", "kept open")
	e.exec("UPDATE hook_events SET processed_at = ? WHERE bot_id = 'b'", db.IsoIn(-900))
	if got := e.sweep(nil, 8*minute); len(got) != 0 {
		t.Fatalf("closed before the restarted clock expired: %v", got)
	}
	ids(t, e.sweep(nil, 14*minute), "t1")
}

func TestALateSubagentStopDefersTheCloseOnceAndThenConverges(t *testing.T) {
	e := newEnv(t)
	e.hook("SubagentStop", db.IsoIn(-60), map[string]any{"agent_id": "a1", "agent_type": "Explore"})
	e.ageTurn(600)
	e.observeIdle()
	if got := e.sweep(nil, 6*minute); len(got) != 0 {
		t.Fatalf("closed: %v", got)
	}
	e.exec("UPDATE hook_events SET processed_at = ? WHERE bot_id = 'b'", db.IsoIn(-900))
	if got := e.sweep(nil, 8*minute); len(got) != 0 {
		t.Fatalf("closed early: %v", got)
	}
	ids(t, e.sweep(nil, 14*minute), "t1")
	if e.status("t1") == "in_flight" {
		t.Fatal("still in flight")
	}
}

func TestAnUnconfirmedIdleTurnIsNotCompletedWithoutAProvenReply(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET delivery='unknown', delivery_verified=0 WHERE id='t1'")
	ok, err := e.s.closeLocked(context.Background(), e.runRow("r"), e.turnRow("t1"), CloseWhy{Idle: 5 * minute})
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	turn := e.turnRow("t1")
	eq(t, turn.Status+"/"+turn.Delivery, "failed/unknown", "state")
	if notes := e.systemNotes("t1"); len(notes) != 1 || !strings.Contains(notes[0], "送出未確認") {
		t.Fatalf("notes = %v", notes)
	}
}

func TestANeverSentPendingTurnIsFailedNotCompletedByTheIdleSweep(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET delivery='pending' WHERE id='t1'")
	e.observeIdle()
	ids(t, e.sweep(nil, 6*minute), "t1")
	turn := e.turnRow("t1")
	eq(t, turn.Status+"/"+turn.Delivery, "failed/failed", "state")
	if e.scalar("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='assistant'") != "0" {
		t.Fatal("assistant message on a never-sent turn")
	}
	if notes := e.systemNotes("t1"); len(notes) != 1 || !strings.Contains(notes[0], "送出前就卡住") {
		t.Fatalf("notes = %v", notes)
	}
}

func TestAPromptJustSentToALongIdleBotIsNotMistakenForAStuckTurn(t *testing.T) {
	e := newEnv(t)
	e.observeIdle()
	sent := e.clock.Now().Add(15*minute - 9*time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	e.exec("UPDATE turns SET created_at = ?, delivered_at = ? WHERE id = 't1'", sent, sent)
	if got := e.sweep(nil, 15*minute); len(got) != 0 {
		t.Fatalf("closed a turn sent 9s ago: %v", got)
	}
	eq(t, e.status("t1"), "in_flight", "status")
	ids(t, e.sweep(nil, 21*minute), "t1")
	if notes := e.systemNotes("t1"); len(notes) != 1 || !strings.Contains(notes[0], "閒置 6 分鐘") {
		t.Fatalf("notes = %v", notes)
	}
}

func TestAReplyProvenByTheTranscriptCompletesTheTurnAndIsBackfilled(t *testing.T) {
	e := newEnv(t)
	e.msg("t1", "user", "部署 6b84fa5")
	e.writeTranscript(claudeUser("部署 6b84fa5"), claudeAssistant("end_turn", textPart("部署完成：pid 42894")))
	e.observeIdle()
	eq(t, len(e.sweep(nil, 6*minute)), 1, "closed")
	eq(t, e.status("t1"), "completed", "status")
	eq(t, e.scalar("SELECT source || '|' || content FROM messages WHERE turn_id='t1' AND role='assistant'"), "transcript|部署完成：pid 42894", "reply")
	eq(t, len(e.systemNotes("t1")), 0, "no explanation needed")
}

func TestAPromptTheCLIWrappedAsPastedContentStillProvesTheReply(t *testing.T) {
	e := newEnv(t)
	prompt := "請只回覆 OK 兩個字母，不要多說任何其他的話，也不要使用任何工具。"
	e.msg("t1", "user", prompt)
	wrapped := "\n\n<pasted_content id=\"c4ab\">\n" + prompt + "\n</pasted_content id=\"c4ab\">\n"
	e.writeTranscript(claudeUser(wrapped), claudeAssistant("end_turn", textPart("OK")))
	e.observeIdle()
	eq(t, len(e.sweep(nil, 6*minute)), 1, "closed")
	eq(t, e.status("t1"), "completed", "status")
	eq(t, e.scalar("SELECT content FROM messages WHERE turn_id='t1' AND role='assistant'"), "OK", "reply")
}

func TestAStuckTurnWhoseProofCannotBeReadIsLeftForTheNextSweep(t *testing.T) {
	e := newEnv(t)
	e.msg("t1", "user", "部署 6b84fa5")
	e.writeTranscript(claudeUser("部署 6b84fa5"), claudeAssistant("end_turn", textPart("部署完成：pid 42894")))
	run, turn := e.runRow("r"), e.turnRow("t1")
	e.h.echoErr = errUnreadable
	if _, err := e.s.closeLocked(context.Background(), run, turn, CloseWhy{Idle: 6 * minute}); err == nil {
		t.Fatal("an unreadable prompt must be an error, not unproven")
	}
	e.h.echoErr = nil
	eq(t, e.status("t1"), "in_flight", "left open")
	ok, err := e.s.closeLocked(context.Background(), run, turn, CloseWhy{Idle: 6 * minute})
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	eq(t, e.status("t1"), "completed", "proven")
	eq(t, e.scalar("SELECT content FROM messages WHERE turn_id='t1' AND role='assistant'"), "部署完成：pid 42894", "reply")
}

func TestWorkingOrBlockedIsNeverCollectedAndABlipOfWorkRestartsTheClock(t *testing.T) {
	e := newEnv(t)
	e.observeIdle()
	for _, status := range []string{"working", "blocked"} {
		e.exec("UPDATE runs SET agent_status = ? WHERE id = 'r'", status)
		if got := e.sweep(nil, 30*minute); len(got) != 0 {
			t.Fatalf("%s collected: %v", status, got)
		}
		eq(t, e.status("t1"), "in_flight", status)
	}
	e.exec("UPDATE runs SET agent_status = 'idle' WHERE id = 'r'")
	back := 30 * minute
	e.s.timers.Observe("r", "idle", e.at(back))
	if got := e.sweep(nil, back+4*minute); len(got) != 0 {
		t.Fatalf("restarted clock closed early: %v", got)
	}
	e.s.timers.Observe("r", "working", e.at(back+4*minute))
	e.s.timers.Observe("r", "idle", e.at(back+4*minute+10*time.Second))
	if got := e.sweep(nil, back+6*minute); len(got) != 0 {
		t.Fatalf("blip of work did not restart the clock: %v", got)
	}
	eq(t, len(e.sweep(nil, back+10*minute)), 1, "finally closed")
}

func TestAStatusChangeSeenOnlyInTheDatabaseRestartsTheClockToo(t *testing.T) {
	e := newEnv(t)
	e.observeIdle()
	e.exec("UPDATE runs SET agent_status = 'working' WHERE id = 'r'")
	if got := e.sweep(nil, 30*minute); len(got) != 0 {
		t.Fatalf("working collected: %v", got)
	}
	e.exec("UPDATE runs SET agent_status = 'idle' WHERE id = 'r'")
	for _, at := range []time.Duration{31 * minute, 34 * minute} {
		if got := e.sweep(nil, at); len(got) != 0 {
			t.Fatalf("closed at %v: %v", at, got)
		}
	}
	eq(t, len(e.sweep(nil, 37*minute)), 1, "closed without events")
}

func TestABotThatStartsWaitingForTheUserWhileItsLockIsHeldIsLeftAlone(t *testing.T) {
	e := newEnv(t)
	e.observeIdle()
	guard, err := e.locks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if got := e.sweep(nil, 6*minute); len(got) != 0 {
		t.Fatalf("swept a locked bot: %v", got)
	}
	e.exec("UPDATE runs SET agent_status = 'blocked' WHERE id = 'r'")
	guard.Unlock()
	if got := e.sweep(nil, 6*minute); len(got) != 0 {
		t.Fatalf("closed a blocked bot: %v", got)
	}
	eq(t, e.status("t1"), "in_flight", "status")
}

func TestABotBelowTheThresholdIsNotWaitedOn(t *testing.T) {
	e := newEnv(t)
	e.observeIdle()
	guard, err := e.locks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Unlock()
	done := make(chan []string, 1)
	go func() { done <- e.sweep(nil, minute) }()
	select {
	case got := <-done:
		if len(got) != 0 {
			t.Fatalf("closed: %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sweep waited on a bot below the threshold")
	}
}

func TestClosingAStuckTurnFlushesThePromptQueuedBehindItUnderTheSameLock(t *testing.T) {
	e := newEnv(t)
	e.observeIdle()
	ids(t, e.sweep(nil, 6*minute), "t1")
	eq(t, strings.Join(e.h.flushed, ","), "b", "flushed bot")
	eq(t, e.h.flushHeld[0], true, "held while flushing")
}

func TestAHostScopedSweepLeavesOtherHostsAlone(t *testing.T) {
	e := newEnv(t)
	e.observeIdle()
	box, local := "box", localHost
	if got := e.sweep(&box, 6*minute); len(got) != 0 {
		t.Fatalf("closed another host's turn: %v", got)
	}
	eq(t, len(e.sweep(&local, 6*minute)), 1, "local")
}

func TestAnAPIBotTurnIsNeverClosedByTheStuckTurnSweep(t *testing.T) {
	e := newEnv(t)
	e.exec(`INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('api','p','api-stuck','claude-api','tok','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('ca','api','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('ra','api','running','idle','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES ('ta','ca','ra','web','in_flight','ok','API bot prompt','2026-01-01T00:00:00.000Z')`)
	e.s.timers.Observe("ra", "idle", e.clock.MonoNow())
	if got := e.sweep(nil, 10*minute); len(got) != 0 && got[0] == "ta" {
		t.Fatalf("api bot closed: %v", got)
	}
	eq(t, e.status("ta"), "in_flight", "api turn")
	run, turn := e.runRow("ra"), e.turnRow("ta")
	if ok, err := e.s.closeStuck(context.Background(), run, turn, CloseWhy{Idle: 10 * minute}); ok || err != nil {
		t.Fatal("closeStuck touched an api bot", ok, err)
	}
	if _, ok := e.s.CloseAfterSessionPaused(context.Background(), "ra", "ta"); ok {
		t.Fatal("session-paused close touched an api bot")
	}
}

func TestTheSweeperPrunesEndedRunsAndSurvivesAReadFailure(t *testing.T) {
	e := newEnv(t)
	e.s.timers.Observe("ghost", "idle", e.clock.MonoNow())
	e.observeIdle()
	e.s.forgetEndedRuns(context.Background())
	if _, ok := e.s.timers.IdleFor("ghost", e.clock.MonoNow()); ok {
		t.Fatal("ghost run kept")
	}
	if _, ok := e.s.timers.IdleFor("r", e.clock.MonoNow()); !ok {
		t.Fatal("live run dropped")
	}
	e.s.timers.Observe("ghost", "idle", e.clock.MonoNow())
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	e.s.forgetEndedRuns(cancelled)
	if _, ok := e.s.timers.IdleFor("ghost", e.clock.MonoNow()); !ok {
		t.Fatal("pruned on a failed read")
	}
}

func TestAnAgyHoldOrADraftRecoveryLeavesTheTurnInFlight(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind = 'agy' WHERE id = 'b'")
	e.h.agyHold = true
	e.observeIdle()
	if got := e.sweep(nil, 6*minute); len(got) != 0 {
		t.Fatalf("closed while agy holds: %v", got)
	}
	e.h.agyHold = false
	e.h.recovery = Wait
	if got := e.sweep(nil, 6*minute); len(got) != 0 {
		t.Fatalf("closed while the draft recovery waits: %v", got)
	}
	e.h.recovery = Failed
	ids(t, e.sweep(nil, 6*minute), "t1")
	eq(t, e.status("t1"), "in_flight", "Failed means the recovery already settled it")
	e.h.recovery = Proceed
	e.h.recErr = errUnreadable
	if got := e.sweep(nil, 6*minute); len(got) != 0 {
		t.Fatalf("closed despite a recovery error: %v", got)
	}
	e.h.recErr = nil
	ids(t, e.sweep(nil, 6*minute), "t1")
	eq(t, e.status("t1"), "completed_fallback", "finally closed")
}

func TestSweepOffersAnIdleBotsFailedUnknownTurnToTheHeal(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET status='failed', delivery_verified=0 WHERE id='t1'")
	for i := 0; i < 50; i++ {
		e.sweep(nil, 0)
		e.h.mu.Lock()
		n := len(e.h.healed)
		e.h.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	if len(e.h.healed) != 1 || e.h.healed[0] != "t1" {
		t.Fatalf("healed=%v want [t1]", e.h.healed)
	}
}

func TestSweepDoesNotOfferAWorkingBotsFailedTurnToTheHeal(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET status='failed', delivery_verified=0 WHERE id='t1'")
	e.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	e.sweep(nil, 0)
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	if len(e.h.healed) != 0 {
		t.Fatalf("healed=%v want none while working", e.h.healed)
	}
}
