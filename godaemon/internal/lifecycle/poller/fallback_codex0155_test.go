package poller

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fixtureText(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func codexTurn(t *testing.T, scr, prompt string) (*fbEnv, string, string, string) {
	e := newFB(t)
	bot := e.bot("cx", "codex")
	run, turn := e.inFlight(bot)
	e.exec("UPDATE turns SET prompt_text=? WHERE id=?", prompt, turn)
	e.setScreen(bot, scr)
	return e, bot, run, turn
}

func (e *fbEnv) rows(query string, args ...any) []string {
	return e.strings(query, args...)
}

const syntheticCompact = "• 上一則已由 hook 落過的回覆。\n\n  Worked for 21s • 11:03 AM\n\n• Context compacted · 1m 14s\n\n  Worked for 1m 14s • 11:57 AM\n\n› \n"

func TestSyntheticCodexManualAndExternalCompactStoreOnlyASystemNote(t *testing.T) {
	for _, c := range [][2]string{{"external", "/compact"}, {"web", "/compact"}, {"external", "/compact 保留問題脈絡"}} {
		e, bot, run, turn := codexTurn(t, syntheticCompact, c[1])
		conv := e.conv(bot)
		e.exec("UPDATE turns SET origin=? WHERE id=?", c[0], turn)
		e.insertMessage(conv, nil, "assistant", "上一則已由 hook 落過的回覆。", "hook")
		if !e.try(run, turn) {
			t.Fatalf("%v not closed", c)
		}
		eq(t, e.status(turn), "completed", "status")
		got := e.rows("SELECT role||'|'||content||'|'||source||'|'||incomplete FROM messages WHERE turn_id=?", turn)
		if !slices.Equal(got, []string{"system|Codex 已壓縮 · 1m 14s|system|0"}) {
			t.Fatalf("%v: %v", c, got)
		}
		again := e.aTurn(bot, run, "in_flight")
		e.exec("UPDATE turns SET origin='external',prompt_text='/compact' WHERE id=?", again)
		e.exec("UPDATE runs SET last_read_tail_hash='stale' WHERE id=?", run)
		if !e.try(run, again) {
			t.Fatal("again not closed")
		}
		eq(t, e.one("SELECT COUNT(*) FROM messages WHERE conversation_id=?", conv), "2", "count")
	}
}

func TestSyntheticCodexCompactUsesDeliveredInputInsteadOfRoutingMentions(t *testing.T) {
	e, bot, run, turn := codexTurn(t, syntheticCompact, "/compact")
	e.insertMessage(e.conv(bot), &turn, "user", "@cx /compact", "web")
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	eq(t, e.status(turn), "completed", "status")
	got := e.rows("SELECT role||'|'||content FROM messages WHERE turn_id=? AND role<>'user'", turn)
	if !slices.Equal(got, []string{"system|Codex 已壓縮 · 1m 14s"}) {
		t.Fatalf("%v", got)
	}
}

func TestSyntheticCodexCompactionWordsAreStoredAndCompleteNormalTurns(t *testing.T) {
	for _, echo := range []string{"", "› Reply with the requested text\n"} {
		for _, answer := range []string{"Context compacted", "Context compacted successfully; here is the summary.", "Context compacted · 3s"} {
			scr := "• Previous answer\nWorked for 21s • 11:03 AM\n" + echo + "• " + answer + "\nWorked for 3s • 11:58 AM\n› \n"
			e, _, run, turn := codexTurn(t, scr, "Reply with the requested text")
			if !e.try(run, turn) {
				t.Fatal(answer)
			}
			eq(t, e.status(turn), "completed_fallback", answer)
			got := e.rows("SELECT role||'|'||content||'|'||source FROM messages WHERE turn_id=?", turn)
			if !slices.Equal(got, []string{"assistant|" + answer + "|terminal_fallback"}) {
				t.Fatalf("%q: %v", echo+answer, got)
			}
		}
	}
}

func TestSyntheticCodexWarmCompactKeepsTheExistingSystemNote(t *testing.T) {
	e, bot, run, turn := codexTurn(t, syntheticCompact, "/compact")
	conv := e.conv(bot)
	e.exec("UPDATE turns SET origin='external' WHERE id=?", turn)
	now := e.clock.Now()
	e.host.warmAt = &now
	e.insertMessage(conv, nil, "system", "主力熱壓", "system")
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	got := e.rows("SELECT role||'|'||content FROM messages WHERE conversation_id=?", conv)
	if !slices.Equal(got, []string{"system|主力熱壓"}) {
		t.Fatalf("%v", got)
	}
}

func (e *fbEnv) writeFile(path, body string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func TestSyntheticCodexAutoCompactWithoutAnAnswerWaitsThenRecordsOneReply(t *testing.T) {
	e, bot, run, turn := codexTurn(t, syntheticCompact, "繼續修正")
	e.exec("UPDATE turns SET delivered_at=created_at WHERE id=?", turn)
	since := e.one("SELECT delivered_at FROM turns WHERE id=?", turn)
	home := filepath.Join(e.dataDir, "synthetic-codex-home")
	e.writeFile(filepath.Join(home, "sessions/2026/10/20/rollout-2026-10-20T11-56-00-synthetic-compact.jsonl"),
		jsonString(t, map[string]any{"timestamp": since, "type": "compacted", "payload": map[string]any{"replacement_history": []any{map[string]any{"role": "assistant", "content": "old answer"}}}})+"\n")
	e.exec("UPDATE bots SET env_json=? WHERE id=?", jsonString(t, map[string]any{"CODEX_HOME": home}), bot)
	e.exec("UPDATE runs SET native_session_id='synthetic-compact' WHERE id=?", run)
	for range 2 {
		if e.try(run, turn) {
			t.Fatal("closed while compaction waits")
		}
		eq(t, e.status(turn), "in_flight", "status")
		eq(t, e.one("SELECT COUNT(*) FROM messages WHERE turn_id=?", turn), "0", "no chrome bubble or system message")
	}
	e.setScreen(bot, strings.Replace(syntheticCompact, "› \n", "• 修好了。\nWorked for 8s • 11:58 AM\n› \n", 1))
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	if e.try(run, turn) {
		t.Fatal("closed twice")
	}
	eq(t, e.status(turn), "completed_fallback", "status")
	if got := e.rows("SELECT role||'|'||content FROM messages WHERE turn_id=?", turn); !slices.Equal(got, []string{"assistant|修好了。"}) {
		t.Fatalf("%v", got)
	}
}

func TestSyntheticQueuedCodexTurnDoesNotAdoptCompactionBeforeDelivery(t *testing.T) {
	for _, delivered := range []any{"2026-10-20T11:20:00Z", nil, "invalid"} {
		scr := "Worked for 21s • 11:03 AM\n• Context compacted · 3s\nWorked for 3s • 11:58 AM\n› \n"
		e, bot, run, turn := codexTurn(t, scr, "Reply with the requested text")
		e.exec("UPDATE turns SET created_at='2026-10-20T11:00:00Z',delivered_at=? WHERE id=?", delivered, turn)
		home := filepath.Join(e.dataDir, "synthetic-queued-codex-home")
		e.writeFile(filepath.Join(home, "sessions/2026/10/20/rollout-2026-10-20T11-00-00-synthetic-queue.jsonl"),
			jsonString(t, map[string]any{"timestamp": "2026-10-20T11:10:00Z", "type": "compacted", "payload": map[string]any{}})+"\n"+
				jsonString(t, map[string]any{"timestamp": "2026-10-20T11:20:00Z", "type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Reply with the requested text"}}}})+"\n")
		e.exec("UPDATE bots SET env_json=? WHERE id=?", jsonString(t, map[string]any{"CODEX_HOME": home}), bot)
		e.exec("UPDATE runs SET native_session_id='synthetic-queue' WHERE id=?", run)
		if !e.try(run, turn) {
			t.Fatalf("%v", delivered)
		}
		eq(t, e.status(turn), "completed_fallback", "status")
		if got := e.rows("SELECT role||'|'||content FROM messages WHERE turn_id=?", turn); !slices.Equal(got, []string{"assistant|Context compacted · 3s"}) {
			t.Fatalf("%v: %v", delivered, got)
		}
	}
}

func TestSyntheticCodexAutoCompactKeepsTheAnswerAndClosesTheTurn(t *testing.T) {
	scr := strings.Replace(syntheticCompact, "› \n", "• 修好了。\n\n  Worked for 8s • 11:58 AM\n\n› \n", 1)
	e, _, run, turn := codexTurn(t, scr, "繼續修正")
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	eq(t, e.status(turn), "completed_fallback", "status")
	if got := e.rows("SELECT role||'|'||content FROM messages WHERE turn_id=?", turn); !slices.Equal(got, []string{"assistant|修好了。"}) {
		t.Fatalf("%v", got)
	}
}

func TestSyntheticCodexCompletionChromeCannotDefeatHookReplyDedupe(t *testing.T) {
	e, bot, run, turn := codexTurn(t, "• 已完成。\n  第二行。\n\nWorked for 21s • 11:03 AM\n\n› \n", "")
	e.exec("UPDATE turns SET origin='external' WHERE id=?", turn)
	conv := e.conv(bot)
	e.insertMessage(conv, nil, "assistant", "已完成。\n第二行。", "hook")
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	eq(t, e.one("SELECT COUNT(*) FROM messages WHERE conversation_id=?", conv), "1", "count")
}

func TestACodexStillThinkingUnderASummaryHeaderIsNotClosed(t *testing.T) {
	working := fixtureText(t, "codex-0.155-working.txt")
	summary := strings.ReplaceAll(working, "Working (0s • esc to interrupt)", "Planning the fix for the poller (12s • esc to interrupt)")
	for _, scr := range []string{working, fixtureText(t, "codex-0.155-working-summary.txt"), summary} {
		e, _, run, turn := codexTurn(t, scr, "Reply with only the word PONG. Do not use tools.")
		if e.try(run, turn) {
			t.Fatal("還在想：不收")
		}
		eq(t, e.status(turn), "in_flight", "status")
	}
}

func TestAFinishedCodexTurnIsStoredWithoutItsCompletionLine(t *testing.T) {
	e, _, run, turn := codexTurn(t, fixtureText(t, "codex-0.155-finished.txt"), "Reply with exactly: CODEX OK")
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	reply := e.one("SELECT content FROM messages WHERE turn_id=? AND role='assistant'", turn)
	eq(t, reply, "CODEX OK", "reply")
	if strings.Contains(reply, "done") {
		t.Fatal(reply)
	}
}

func TestACodex0180CompactTurnSettlesFromItsScreen(t *testing.T) {
	e, _, run, turn := codexTurn(t, fixtureText(t, "codex-0.180.0-compacted.txt"), "/compact")
	e.exec("UPDATE turns SET origin='external' WHERE id=?", turn)
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	eq(t, e.status(turn), "completed", "status")
	if got := e.rows("SELECT role||'|'||content FROM messages WHERE turn_id=?", turn); !slices.Equal(got, []string{"system|Codex 已壓縮 · 2s"}) {
		t.Fatalf("%v", got)
	}
}
