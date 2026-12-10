package poller

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func claudeScreen(reply string) string {
	return "❯ 派工\n⏺ " + reply + "\n\n✻ Worked for 3s\n────────────────\n❯ \n────────────────\n"
}

func (e *fbEnv) inFlight(bot string) (string, string) {
	run := e.fakeRun(bot)
	return run, e.aTurn(bot, run, "in_flight")
}

func (e *fbEnv) closeCalls(method string) int {
	n := 0
	for _, c := range e.calls.Snapshot() {
		if c.Port == "turn_close" && c.Method == method {
			n++
		}
	}
	return n
}

func TestAFallbackCloseEndsTheCompactingMarkTheHookOpened(t *testing.T) {
	e := newFB(t)
	bot := e.bot("compactor", "claude")
	run, turn := e.inFlight(bot)
	e.setScreen(bot, claudeScreen("壓縮完繼續做完了"))
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	if !slices.Equal(e.host.compactEnd, []ports.RunID{ports.RunID(run)}) {
		t.Fatalf("PreCompact 開的標記跟著備援收掉: %v", e.host.compactEnd)
	}
}

func TestAFallbackReplyMarksAndThenClearsLoginNeeded(t *testing.T) {
	e := newFB(t)
	bot := e.bot("logout-fb", "claude")
	e.exec("UPDATE bots SET identity='cc1' WHERE id=?", bot)
	run, turn := e.inFlight(bot)
	e.setScreen(bot, claudeScreen("Not logged in · Please run /login"))
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	if e.closeCalls("auth_failure") != 1 || e.closeCalls("ok") != 0 {
		t.Fatalf("備援收到的授權失敗一樣標要登入: %v", e.calls.Snapshot())
	}
	turn = e.aTurn(bot, run, "in_flight")
	e.setScreen(bot, claudeScreen("登入之後正常答完"))
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	if e.closeCalls("ok") != 1 {
		t.Fatalf("正常答完清掉標記: %v", e.calls.Snapshot())
	}
}

func codexWithRollout(t *testing.T, e *fbEnv, answer string) (string, string, string) {
	session := "01a18888-0000-7000-8000-000000002233"
	bot := e.bot("cx-limit", "codex")
	home := e.writeRollout("fallback-codex-home", session, "2026/11/27",
		jsonString(t, map[string]any{"type": "response_item", "timestamp": "2026-11-27T01:00:00Z", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "派工"}}}})+"\n"+
			jsonString(t, map[string]any{"type": "event_msg", "timestamp": "2026-11-27T01:00:05Z", "payload": map[string]any{"type": "task_complete", "last_agent_message": answer}})+"\n")
	e.exec("UPDATE bots SET env_json=? WHERE id=?", jsonString(t, map[string]any{"CODEX_HOME": home}), bot)
	run, turn := e.inFlight(bot)
	e.exec("UPDATE runs SET native_session_id=? WHERE id=?", session, run)
	e.exec("UPDATE turns SET created_at='2026-11-27T00:59:50Z', delivered_at='2026-11-27T00:59:50Z' WHERE id=?", turn)
	e.setScreen(bot, "› 派工\n• "+answer+"\n› ")
	return bot, run, turn
}

func TestACodexRolloutReplyFromTheFallbackClearsTheLimitHit(t *testing.T) {
	e := newFB(t)
	_, run, turn := codexWithRollout(t, e, "撞限過後正常答完")
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	eq(t, e.one("SELECT source FROM messages WHERE turn_id=? AND role='assistant'", turn), "transcript", "source")
	if e.closeCalls("clear_limit") != 1 {
		t.Fatalf("rollout 的原生回覆＝帳號又能跑了: %v", e.calls.Snapshot())
	}
}

func TestAScrapedCodexReplyDoesNotClearTheLimitHit(t *testing.T) {
	e := newFB(t)
	bot := e.bot("cx-scraped", "codex")
	run, turn := e.inFlight(bot)
	e.setScreen(bot, "› 派工\n• 畫面上的回覆\n› ")
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	if e.closeCalls("clear_limit") != 0 {
		t.Fatalf("畫面刮來的可能是舊畫面：不清: %v", e.calls.Snapshot())
	}
}

func TestATurnPausedAtANumberedMenuIsNotClosedAndTheMenuIsNotStored(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-session-paused.txt")
	if err != nil {
		t.Fatal(err)
	}
	e := newFB(t)
	bot := e.bot("paused", "claude")
	run, turn := e.inFlight(bot)
	e.exec("UPDATE turns SET prompt_text='派工' WHERE id=?", turn)
	e.setScreen(bot, "❯ 派工\n\n"+string(raw))
	if e.try(run, turn) {
		t.Fatal("停在選單上：不收")
	}
	eq(t, e.status(turn), "in_flight", "status")
	eq(t, e.one("SELECT COUNT(*) FROM messages WHERE turn_id=?", turn), "0", "選單那幾行不是回覆")
	e.setScreen(bot, "❯ 派工\n\n⏺ 做完了。\n\n✻ Cooked for 3s\n────────\n❯ \n────────\n")
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	reply := e.one("SELECT content FROM messages WHERE turn_id=? AND role='assistant'", turn)
	if !strings.Contains(reply, "做完了") || strings.Contains(reply, "Edit prompt") {
		t.Fatal(reply)
	}
}

func TestALimitBannerWhoseKeyIsUnknownIsOwedByTheFallback(t *testing.T) {
	e := newFB(t)
	bot := e.bot("cx", "codex")
	e.exec("UPDATE bots SET identity='cx0' WHERE id=?", bot)
	run, turn := e.inFlight(bot)
	banner := "■ You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2099 6:43 PM."
	e.setScreen(bot, "› 派工\n\n"+banner+"\n\n› \n")
	if !e.try(run, turn) {
		t.Fatal("回合照樣收")
	}
	eq(t, e.status(turn), "failed", "status")
	if len(e.host.marked) != 1 || !strings.HasPrefix(e.host.marked[0], "codex:"+bot+":") {
		t.Fatalf("撞限交給 mark_codex_limit_hit（欠著由它處理）: %v", e.host.marked)
	}
	if len(e.host.shadow) != 1 {
		t.Fatalf("shadow judge sample: %v", e.host.shadow)
	}
}

const quoteBanner = "■ You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/codex/settings/usage to purchase more credits or try again at Sep 19th, 2099 6:43 PM."

func quoting(kind, footer string) string {
	quoted := map[string]string{
		"cat":     "  └ " + quoteBanner,
		"plain":   "  └ You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2099 6:43 PM.",
		"bullet":  "  " + quoteBanner,
		"diff":    "  └ +ERROR: You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2099 6:43 PM.",
		"source":  "  └ daemon/src/lifecycle/screen.rs:566:    let hit = lower.contains(\"hit your usage limit\")",
		"source2": "  └ daemon/src/lifecycle/screen.rs:567:        || (lower.contains(\"usage limit\") && (lower.contains(\"try again\") || lower.contains(\"upgrade to\")));",
		"panic":   "  └ thread 'x' panicked at src/a.rs:1:1: expected no hit: [\"ERROR: You've hit your usage limit. try again later\"]",
	}[kind]
	return "› 讀一下這個\n\n• Ran cat notes.txt\n" + quoted + "\n\n• 讀完了，這是舊的紀錄，跟現在無關。\n\n  done Aug 2 at 3:00 AM\n\n› Ask Codex to do anything\n\n" + footer + "\n"
}

func TestATurnThatOnlyQuotesTheLimitBannerFinishesNormally(t *testing.T) {
	for _, footer := range []string{"  gpt-6-astra low · /private/tmp/am-g1-codex0155-cwd", "  gpt-6-astra medium · /private/tmp · Context 0% used · 5h 100% left · weekly 66% left"} {
		for _, kind := range []string{"cat", "plain", "bullet", "diff", "source", "source2", "panic"} {
			e := newFB(t)
			bot := e.bot("cx", "codex")
			run, turn := e.inFlight(bot)
			e.setScreen(bot, quoting(kind, footer))
			if !e.try(run, turn) {
				t.Fatalf("%s／%s: not closed", kind, footer)
			}
			eq(t, e.status(turn), "completed_fallback", kind+"／"+footer+"：備援照一般回覆收，不是撞限")
			if len(e.host.marked) != 0 {
				t.Fatalf("%s／%s: %v", kind, footer, e.host.marked)
			}
		}
	}
}
