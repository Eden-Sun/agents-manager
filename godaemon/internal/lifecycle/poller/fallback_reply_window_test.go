package poller

import (
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
)

func codexEmptyHookCase(t *testing.T, hasError, hasPartial bool) {
	e := newFB(t)
	bot := e.bot("cx-native-error", "codex")
	run := e.fakeRun(bot)
	session := "01a18888-0000-7000-8000-000000000002"
	e.exec("UPDATE runs SET native_session_id=? WHERE id=?", session, run)
	var errVal any
	if hasError {
		errVal = map[string]any{"message": "Access to this deployment ended.", "codex_error_info": "model_not_found"}
	}
	var partial any
	if hasPartial {
		partial = "Access to this deployment ended."
	}
	home := e.writeRollout("codex_error_home", session, "2026/10/25", jsonString(t, map[string]any{"type": "event_msg", "timestamp": "2026-10-25T01:00:00Z", "payload": map[string]any{"type": "task_started", "turn_id": "native-error"}})+"\n"+jsonString(t, map[string]any{"type": "response_item", "timestamp": "2026-10-25T01:00:01Z", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "test prompt"}}}})+"\n"+jsonString(t, map[string]any{"type": "event_msg", "timestamp": "2026-10-25T01:00:05Z", "payload": map[string]any{"type": "task_complete", "turn_id": "native-error", "last_agent_message": partial, "error": errVal}})+"\n")
	e.exec("UPDATE bots SET env_json=? WHERE id=?", jsonString(t, map[string]any{"CODEX_HOME": home}), bot)
	turn := e.aTurn(bot, run, "in_flight")
	e.exec("UPDATE turns SET prompt_text='test prompt', delivery='ok', native_turn_id='native-error', created_at='2026-10-25T00:59:50Z', delivered_at='2026-10-25T00:59:50Z' WHERE id=?", turn)
	e.setScreen(bot, "› test prompt\n\n› \n")

	if !e.try(run, turn) {
		t.Fatal("fallback did not close the turn")
	}
	status := e.status(turn)
	turnErr := e.nullable("SELECT turn_error FROM runs WHERE id=?", run)
	msgs := e.strings("SELECT content FROM messages WHERE turn_id=? AND role='system'", turn)
	if hasError {
		eq(t, status, "failed", "status")
		if turnErr == nil || *turnErr != "Access to this deployment ended." {
			t.Fatalf("turn_error %v", turnErr)
		}
		if !slices.Equal(msgs, []string{"Access to this deployment ended."}) {
			t.Fatalf("system %v", msgs)
		}
		rows := e.replyRows(turn)
		var want [][3]string
		if hasPartial {
			want = [][3]string{{"Access to this deployment ended.", "transcript", "1"}}
		}
		if len(rows) != len(want) || (len(want) == 1 && (rows[0][0] != want[0][0] || rows[0][2] != want[0][2])) {
			t.Fatalf("replies %v want %v", rows, want)
		}
	} else {
		eq(t, status, "completed_fallback", "status")
		if turnErr != nil {
			t.Fatalf("turn_error %v", *turnErr)
		}
		if len(msgs) != 0 {
			t.Fatalf("system %v", msgs)
		}
	}
	if e.try(run, turn) {
		t.Fatal("second fallback must not close again")
	}
}

func TestCodexEmptyHookThenNativeErrorFailsOnce(t *testing.T) { codexEmptyHookCase(t, true, false) }

func TestCodexEmptyHookWithoutErrorCompletesFallback(t *testing.T) {
	codexEmptyHookCase(t, false, false)
}

func TestCodexEmptyHookLateAfterNativeErrorIsDeduplicated(t *testing.T) {
	codexEmptyHookCase(t, true, false)
}

func TestCodexEmptyHookWithPartialReplyAndErrorPreservesBoth(t *testing.T) {
	codexEmptyHookCase(t, true, true)
}

func longReply() string {
	return "⏺ ## 1977 調查報告\n\n**結論**\n- 游標切頭\n- 備援截尾\n\n## 修法\n\n" + strings.Repeat("**細節** 說明文字很長很長很長。\n", 120) + "\n## 驗證\n- 全綠"
}

func screenWith(reply string) string {
	return "❯ 做個調查\n\n" + reply + "\n\n✻ Worked for 3s · done 5:08 PM\n\n───────────\n❯ \n───────────\n"
}

func claudeFallback(t *testing.T, scr, prompt string, cursor *string) (*fbEnv, string, string) {
	e := newFB(t)
	bot := e.bot("cl-window", "claude")
	run := e.fakeRun(bot)
	turn := e.aTurn(bot, run, "in_flight")
	e.exec("UPDATE turns SET prompt_text=? WHERE id=?", prompt, turn)
	e.exec("UPDATE runs SET last_read_tail_hash=? WHERE id=?", cursor, run)
	e.setScreen(bot, scr)
	return e, run, turn
}

func TestALongMultiSectionReplyIsStoredWholeWhenTheCursorSitsMidReply(t *testing.T) {
	scr := screenWith(longReply())
	cursor := screen.TailHash(scr[:strings.Index(scr, "## 修法")])
	e, run, turn := claudeFallback(t, scr, "做個調查", &cursor)
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	got := e.replies(turn)
	if len(got) != 1 {
		t.Fatalf("%v", got)
	}
	if !strings.HasPrefix(got[0], "## 1977 調查報告") {
		t.Fatalf("頭被切掉了：%.40s", got[0])
	}
	if !strings.Contains(got[0], "**結論**") || !strings.HasSuffix(got[0], "- 全綠") {
		t.Fatalf("%s", got[0])
	}
}

func TestChromeBelowTheReplyIsNotStoredWithIt(t *testing.T) {
	scr := "❯ 做個調查\n\n⏺ ## 結論\n\n內容一行。\n\n✻ Worked for 3s · done 5:08 PM\n\n───────────\n❯ \n───────────\n  ⏵⏵ accept edits on\n"
	e, run, turn := claudeFallback(t, scr, "做個調查", nil)
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	if got := e.replies(turn); !slices.Equal(got, []string{"## 結論\n\n內容一行。"}) {
		t.Fatalf("%q", got)
	}
}

func TestAnIndentedQuoteOfThePromptInTheReplyDoesNotMoveTheCut(t *testing.T) {
	scr := "❯ 做個調查\n\n⏺ 結論如下。\n  ❯ 做個調查 是你那句\n\n後續說明。\n\n───────────\n❯ \n───────────\n"
	e, run, turn := claudeFallback(t, scr, "做個調查", nil)
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	got := e.replies(turn)
	if len(got) != 1 {
		t.Fatalf("%v", got)
	}
	if !strings.HasPrefix(got[0], "結論如下。") {
		t.Fatalf("%s", got[0])
	}
	if !strings.Contains(got[0], "  ❯ 做個調查 是你那句") || !strings.HasSuffix(got[0], "後續說明。") {
		t.Fatalf("%s", got[0])
	}
}

func TestAnEchoThatDoesNotMatchWhatWasSentFallsBackToTheCursor(t *testing.T) {
	e, run, turn := claudeFallback(t, screenWith(longReply()), "別句話", nil)
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	if got := e.replies(turn); !strings.HasPrefix(got[0], "## 1977 調查報告") {
		t.Fatalf("%.40s", got[0])
	}
}

func TestScreenReplyKeepsStatusRowsOutOfAWiderWindow(t *testing.T) {
	text := "❯ 做個調查\n⏺ ## 結論\n\n內容。\n\n✻ Worked for 3s · done 5:08 PM\n\n───────────\n❯ \n───────────\n  ⏵⏵ accept edits on\n"
	window, ok := screen.SliceAfterSentEcho("claude", text, []string{"做個調查"})
	if !ok {
		t.Fatal("no echo")
	}
	if got, ok := ScreenReply(claude.Parser{}, "claude", window, []string{"做個調查"}); !ok || got != "## 結論\n\n內容。" {
		t.Fatalf("%q %v", got, ok)
	}
}

func codexRolloutCase(t *testing.T, name, session string, lines []map[string]any, prompt, created, scr string) (*fbEnv, string) {
	e := newFB(t)
	bot := e.bot(name, "codex")
	run := e.fakeRun(bot)
	if session != "" {
		e.exec("UPDATE runs SET native_session_id=? WHERE id=?", session, run)
		var body []string
		for _, l := range lines {
			body = append(body, jsonString(t, l))
		}
		home := e.writeRollout("home-"+name, session, "2026/10/25", strings.Join(body, "\n"))
		e.exec("UPDATE bots SET env_json=? WHERE id=?", jsonString(t, map[string]any{"CODEX_HOME": home}), bot)
	}
	turn := e.aTurn(bot, run, "in_flight")
	e.exec("UPDATE turns SET prompt_text=?, created_at=?, delivered_at=? WHERE id=?", prompt, created, created, turn)
	e.setScreen(bot, scr)
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	return e, turn
}

func userLine(ts, text string) map[string]any {
	return map[string]any{"type": "response_item", "timestamp": ts, "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}}}
}

func completeLine(ts, reply string) map[string]any {
	return map[string]any{"type": "event_msg", "timestamp": ts, "payload": map[string]any{"type": "task_complete", "last_agent_message": reply}}
}

func TestCodexFallbackUsesRolloutReplyWhenAvailable(t *testing.T) {
	e, turn := codexRolloutCase(t, "cx-rollout", "01a18888-0000-7000-8000-000000000001",
		[]map[string]any{userLine("2026-10-25T01:00:00Z", "跑測試"), completeLine("2026-10-25T01:00:05Z", "測試全過")},
		"跑測試", "2026-10-25T00:59:50Z", "› 跑測試\n› 混雜畫面舊內容\n• idle")
	rows := e.replyRows(turn)
	if len(rows) != 1 || rows[0] != [3]string{"測試全過", "transcript", "0"} {
		t.Fatalf("%v", rows)
	}
}

func TestCodexFallbackRejectsPreviousTurnReplyWhenCurrentTurnIncomplete(t *testing.T) {
	e, turn := codexRolloutCase(t, "cx-prev", "01a18888-0000-7000-8000-000000000002",
		[]map[string]any{userLine("2026-10-25T01:00:00Z", "上一回合"), completeLine("2026-10-25T01:00:05Z", "上一回合回覆"), userLine("2026-10-25T01:05:00Z", "本回合")},
		"本回合", "2026-10-25T01:04:50Z", "› 本回合\n終端快照內容\n")
	rows := e.replyRows(turn)
	if len(rows) != 1 || rows[0][1] != "terminal_fallback" || rows[0][2] != "1" {
		t.Fatalf("%v", rows)
	}
}

func TestCodexFallbackFallsBackToScreenWhenRolloutMissing(t *testing.T) {
	e, turn := codexRolloutCase(t, "cx-missing", "", nil, "查狀態", "2026-10-25T01:00:00Z", "› 查狀態\n終端快照回覆\n")
	rows := e.replyRows(turn)
	if len(rows) != 1 || rows[0][1] != "terminal_fallback" || rows[0][2] != "1" {
		t.Fatalf("%v", rows)
	}
}

func TestTerminalFallbackIgnoresDuplicateReplyAlreadyStoredByHook(t *testing.T) {
	e := newFB(t)
	bot := e.bot("cl-dedup", "claude")
	run := e.fakeRun(bot)
	conv := e.conv(bot)
	turn1 := e.aTurn(bot, run, "completed")
	hookReply := "The fake task is completed on `branch-fake` with 42 passing tests.\n\n- Detailed findings: all green"
	e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES (?, ?, ?, 'assistant', ?, 'hook', 0, ?)", "m-hook", conv, turn1, hookReply, "2026-10-25T01:00:00Z")
	turn2 := e.aTurn(bot, run, "in_flight")
	e.exec("UPDATE turns SET origin='web', prompt_text='[daemon fake notice] some results ready', created_at='2026-10-25T01:00:05Z' WHERE id=?", turn2)
	e.setScreen(bot, "⏺ The fake task is completed on branch-fake with 42 passing tests.\n\nDetailed findings: all green\n")

	if !e.try(run, turn2) {
		t.Fatal("not closed")
	}
	eq(t, e.status(turn2), "completed_fallback", "status")
	if rows := e.replyRows(turn2); len(rows) != 0 {
		t.Fatalf("Turn 2 must not store duplicate scraped assistant reply when hook already received it: %v", rows)
	}
	all := e.strings("SELECT source || '|' || incomplete FROM messages WHERE conversation_id=? AND role='assistant'", conv)
	if !slices.Equal(all, []string{"hook|0"}) {
		t.Fatalf("%v", all)
	}
}

var callFoot = "\n" + strings.Repeat("─", 80) + "\n❯ \n" + strings.Repeat("─", 80) + "\n  demo | project | SON5.6 M | 5h:- | 7d left 81%(rst 5d 22h)\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n  ✔ Call · listening · ctrl+x m to mute · ctrl+x h to hang up\n"

func TestTheStartOfAVoiceCallIsNotStoredAsAReply(t *testing.T) {
	for name, talk := range map[string]string{
		"nothing said": "",
		"short":        "\nUser (voice): 喂，聽得到嗎？\n\nClaude (voice): 聽得到，請說。\n",
		"wrapped":      "\nUser (voice): 喂\n\nClaude (voice): 第一行說到這裡\n接著第二行。\n\n另一段也是說的。\n\nUser (voice): 好\n",
	} {
		t.Run(name, func(t *testing.T) {
			e, run, turn := claudeFallback(t, "✻ Worked for 3s · done 5:08 PM\n\n❯ /voice call\n  ⎿  Started a call with Claude.\n"+talk+callFoot, "/voice call", nil)
			if !e.try(run, turn) {
				t.Fatal("the turn was not closed")
			}
			if got := e.replies(turn); len(got) != 0 {
				t.Fatalf("stored %q", got)
			}
		})
	}
}

func TestTalkAroundAReplyIsNotStoredWithIt(t *testing.T) {
	e, run, turn := claudeFallback(t, "❯ 做個調查\n\nUser (voice): 還要多久\n\n⏺ ## 結論\n\n內容一行。\n\nClaude (voice): 快好了\n再等一下\n\n✻ Worked for 3s · done 5:08 PM\n"+callFoot, "做個調查", nil)
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	if got := e.replies(turn); !slices.Equal(got, []string{"## 結論\n\n內容一行。"}) {
		t.Fatalf("%q", got)
	}
}
