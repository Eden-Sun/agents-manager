package hookproc

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func (e env) ago(d time.Duration) string {
	return e.p.Clock.Now().Add(-d).UTC().Format(millisLayout)
}

func (e env) fallback(id, run, conv, origin, prompt string) {
	e.t.Helper()
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, prompt_text, delivery, created_at, completed_at)
VALUES (?,?,?,?,'completed_fallback',?,'ok',?,?)`, id, conv, run, origin, prompt, e.ago(time.Minute), e.ago(30*time.Second))
}

func (e env) say(id, conv, turn, role, content, source string) {
	e.t.Helper()
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,?,?,?,?,?,?)",
		id, conv, turn, role, content, source, e.ago(40*time.Second))
}

func (e env) replies(turn string) string {
	return e.one("SELECT group_concat(content, '|') FROM (SELECT content FROM messages WHERE turn_id=? AND role='assistant' ORDER BY rowid)", turn)
}

func (e env) users(turn string) string {
	return e.one("SELECT group_concat(content, '|') FROM (SELECT content FROM messages WHERE turn_id=? AND role='user' ORDER BY rowid)", turn)
}

func (e env) stopEvent(bot, provider, payload, event string) {
	e.t.Helper()
	if err := e.p.ProcessFor(ctx, body(e.t, bot, provider, payload), &event); err != nil {
		e.t.Fatal(err)
	}
}

const claudeStop = `{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","last_assistant_message":"做完了"}`

func TestAStopCompletesTheInFlightTurnOnceAndAReplayOnlyReannounces(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "跑測試")
	e.stopEvent("c", "claude", claudeStop, "ev1")
	e.stopEvent("c", "claude", claudeStop, "ev1")
	e.send("c", "claude", claudeStop)
	got := e.one("SELECT status || '|' || native_session_id || '|' || native_turn_id || '|' || source_event_id || '|' || delivery_verified FROM turns WHERE id='t1'")
	if got != "completed|s1|p1|ev1|1" || e.replies("t1") != "做完了" || e.turns() != "1" {
		t.Fatal(got, e.replies("t1"), e.turns())
	}
	if e.count("after_turn_end rc t1") != 2 || e.count("message c assistant") != 2 || e.count("background rc") != 3 || !e.log.has("login_ok c") || !e.log.has("owed") {
		t.Fatal(e.log.all())
	}
}

func TestConcurrentDeliveriesOfOneStopLeaveOneTurnAndOneReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	b := body(t, "c", "claude", claudeStop)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := e.p.Process(ctx, b); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if e.turns() != "1" || e.one("SELECT COUNT(*) FROM messages WHERE role='assistant'") != "1" {
		t.Fatal(e.turns())
	}
}

func TestAStopWithoutATurnRecordsAnExternalOne(t *testing.T) {
	t.Parallel()
	e := setup(t)
	stop := `{"type":"agent-turn-complete","thread-id":"s","turn-id":"n","input-messages":["終端打的"],"last-assistant-message":"好"}`
	e.stopEvent("x", "codex", stop, "ev1")
	e.stopEvent("x", "codex", stop, "ev1")
	turn := e.one("SELECT id FROM turns WHERE origin='external' AND status='completed' AND source_event_id='ev1'")
	if e.turns() != "1" || e.users(turn) != "終端打的" || e.replies(turn) != "好" || !e.log.has("notice rx") || !e.log.has("codex_limit x") {
		t.Fatal(e.turns(), e.users(turn), e.replies(turn), e.log.all())
	}
}

func TestAStopForAnotherPromptDoesNotClaimAnUnprovenDelivery(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "網頁送出但沒證實的那一句")
	e.sql("UPDATE turns SET delivery='unknown' WHERE id='t1'")
	e.send("c", "claude", `{"hook_event_name":"Stop","last_assistant_message":"回別的","agm_user_text":"完全無關的終端輸入"}`)
	other := e.one("SELECT id FROM turns WHERE origin='external'")
	if e.status("t1") != "in_flight" || e.users(other) != "完全無關的終端輸入" || e.replies(other) != "回別的" {
		t.Fatal(e.status("t1"), e.users(other))
	}
}

func TestALateStopFillsOrReplacesAFallbackTurnOnlyWithEvidence(t *testing.T) {
	t.Parallel()
	late := `{"hook_event_name":"Stop","prompt_id":"p1","last_assistant_message":"完整回覆","agm_user_text":"跑一次完整測試"}`
	e := setup(t)
	e.fallback("f", "rc", "cc", "web", "跑一次完整測試")
	e.send("c", "claude", late)
	if e.status("f") != "completed" || e.replies("f") != "完整回覆" || e.turns() != "1" {
		t.Fatal(e.status("f"), e.replies("f"), e.turns())
	}

	e = setup(t)
	e.fallback("f", "rc", "cc", "web", "跑一次完整測試")
	e.say("m", "cc", "f", "assistant", "畫面抓到的最後一段", "terminal_fallback")
	e.send("c", "claude", late)
	if e.status("f") != "completed" || e.replies("f") != "完整回覆" || e.one("SELECT source FROM messages WHERE id='m'") != "hook" {
		t.Fatal(e.status("f"), e.replies("f"))
	}

	e = setup(t)
	e.fallback("f", "rc", "cc", "web", "跑一次完整測試")
	e.say("m", "cc", "f", "assistant", "備援回覆", "terminal_fallback")
	e.sql("UPDATE turns SET created_at=? WHERE id='f'", e.ago(-time.Hour))
	e.send("c", "claude", `{"hook_event_name":"Stop","last_assistant_message":"看不出是哪一回合的"}`)
	if e.status("f") != "completed_fallback" || e.replies("f") != "備援回覆" {
		t.Fatal(e.status("f"), e.replies("f"))
	}
}

func TestALateStopGoesToTheFallbackTurnItAnswersNotTheCurrentOne(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rc", "cc", "web", "第一件很長的事情")
	e.turn("t1", "rc", "cc", "web", "第二件完全不同的事")
	e.send("c", "claude", `{"hook_event_name":"Stop","prompt_id":"p1","last_assistant_message":"第一件的回覆","agm_user_text":"第一件很長的事情"}`)
	if e.status("t1") != "in_flight" || e.replies("f") != "第一件的回覆" || !e.log.has("after_turn_end rc f") {
		t.Fatal(e.status("t1"), e.replies("f"), e.log.all())
	}
}

func TestACompletionThatLosesToTheFallbackStillDeliversTheReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	e.p.race = func(point, id string) {
		if point != "hook_before_complete_cas" {
			return
		}
		e.sql("UPDATE turns SET status='completed_fallback', completed_at=? WHERE id=?", e.ago(0), id)
		e.say("m", "cc", id, "assistant", "半段", "terminal_fallback")
	}
	e.stopEvent("c", "claude", claudeStop, "ev1")
	if e.status("t1") != "completed" || e.replies("t1") != "做完了" || e.one("SELECT source_event_id FROM turns WHERE id='t1'") != "ev1" {
		t.Fatal(e.status("t1"), e.replies("t1"))
	}
}

func TestAnExternalTurnKeepsOnePromptAndUpgradesAClippedEcho(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "external", "")
	e.say("m", "cc", "t1", "user", "請幫我把整個測試", "terminal_fallback")
	e.send("c", "claude", `{"hook_event_name":"Stop","prompt_id":"p1","last_assistant_message":"好"}`)
	if e.users("t1") != "請幫我把整個測試" {
		t.Fatal(e.users("t1"))
	}
	e = setup(t)
	e.turn("t1", "rx", "cx", "external", "")
	e.say("m", "cx", "t1", "user", "請幫我把整個測試", "terminal_fallback")
	e.send("x", "codex", `{"type":"agent-turn-complete","input-messages":["請幫我把整個測試跑完再回報"],"last-assistant-message":"好"}`)
	if e.users("t1") != "請幫我把整個測試跑完再回報" {
		t.Fatal(e.users("t1"))
	}
}

func TestAResentPromptIsStoredOnlyWhenTheTranscriptShowsAPersonTypedIt(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"human", "task-notification"} {
		e := setup(t)
		e.host.dir = t.TempDir()
		path := filepath.Join(e.host.dir, "s.jsonl")
		line := `{"type":"user","origin":{"kind":"` + kind + `"},"timestamp":"2026-09-30T00:00:00Z","message":{"role":"user","content":"再跑一次"}}` + "\n"
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		e.turn("t1", "rc", "cc", "external", "")
		e.send("c", "claude", `{"hook_event_name":"Stop","last_assistant_message":"好","transcript_path":"`+path+`"}`)
		want := ""
		if kind == "human" {
			want = "再跑一次"
		}
		if e.users("t1") != want {
			t.Fatal(kind, e.users("t1"))
		}
	}
}

func TestAnAgyFinalStopDoesNotRepeatTheReplyItAlreadyKept(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rg", "cg", "web", "做事")
	e.send("g", "agy", `{"hookEventName":"Stop","fullyIdle":false,"lastUserMessage":"做事","lastAssistantMessage":"完成"}`)
	e.send("g", "agy", `{"hookEventName":"Stop","fullyIdle":true,"lastUserMessage":"做事","lastAssistantMessage":"完成"}`)
	if e.status("t1") != "completed" || e.replies("t1") != "完成" {
		t.Fatal(e.status("t1"), e.replies("t1"))
	}
}

func TestAnAgyStopForAnOlderFallbackTurnCompletesThatOneOnly(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("old", "rg", "cg", "web", "第一件事")
	e.say("m", "cg", "old", "assistant", "進行中的一段", "hook")
	e.turn("t1", "rg", "cg", "web", "完全不同的第二件事")
	e.send("g", "agy", `{"hookEventName":"Stop","fullyIdle":true,"lastUserMessage":"第一件事","lastAssistantMessage":"最後一段"}`)
	if e.status("t1") != "in_flight" || e.status("old") != "completed" || e.replies("old") != "進行中的一段|最後一段" {
		t.Fatal(e.status("t1"), e.status("old"), e.replies("old"))
	}
}

func TestAnEmptyCodexStopKeepsTheNativeTurnInFlight(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rx", "cx", "web", "x")
	e.sql("UPDATE turns SET native_turn_id='n' WHERE id='t1'")
	e.stopEvent("x", "codex", `{"type":"agent-turn-complete","turn-id":"n"}`, "ev1")
	if e.status("t1") != "in_flight" || !e.log.has("progress rx") || !e.log.has("after_turn_end rx t1") {
		t.Fatal(e.status("t1"), e.log.all())
	}
}

func TestOnlyARealGrokReplyAfterDeliveryClearsTheLimit(t *testing.T) {
	t.Parallel()
	for reply, want := range map[string]bool{"好了": true, "API error: overloaded": false} {
		e := setup(t)
		e.turn("t1", "rk", "ck", "web", "x")
		b := body(t, "k", "grok", `{"hookEventName":"stop","lastAssistantMessage":"`+reply+`"}`)
		at := e.ago(0)
		b.ReceivedAt = &at
		if err := e.p.Process(ctx, b); err != nil {
			t.Fatal(err)
		}
		if e.log.has("clear_limit k") != want {
			t.Fatal(reply, e.log.all())
		}
	}
}

const codexOmitted = `{"type":"agent-turn-complete","thread-id":"th","turn-id":"n","cwd":"/p","client":"codex-tui","input-messages":[],"last-assistant-message":null,"messages-omitted":true}`

func TestACodexNotifyThatOmittedItsMessagesLeavesTheTurnToTheRollout(t *testing.T) {
	t.Parallel()
	for name, native := range map[string]string{"native turn not known yet": "NULL", "same native turn": "'n'"} {
		e := setup(t)
		e.turn("t1", "rx", "cx", "web", "x")
		e.sql("UPDATE turns SET native_turn_id=" + native + " WHERE id='t1'")
		e.stopEvent("x", "codex", codexOmitted, "ev1")
		if e.status("t1") != "in_flight" || e.replies("t1") != "" || !e.log.has("progress rx") {
			t.Fatal(name, e.status("t1"), e.replies("t1"), e.log.all())
		}
	}
}

func TestACodexNotifyThatOmittedItsMessagesNeverClosesAnotherNativeTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rx", "cx", "web", "x")
	e.sql("UPDATE turns SET native_turn_id='other' WHERE id='t1'")
	e.stopEvent("x", "codex", codexOmitted, "ev1")
	if e.status("t1") != "in_flight" || e.one("SELECT COUNT(*) FROM turns") != "1" {
		t.Fatal(e.status("t1"), e.one("SELECT COUNT(*) FROM turns"))
	}
	idle := setup(t)
	idle.stopEvent("x", "codex", codexOmitted, "ev1")
	if idle.one("SELECT COUNT(*) FROM turns") != "0" {
		t.Fatal(idle.one("SELECT COUNT(*) FROM turns"))
	}
}
