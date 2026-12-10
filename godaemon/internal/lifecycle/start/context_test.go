package start

import (
	"context"
	"strings"
	"testing"
)

const insertExitedRun = `INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at, ended_at, native_session_id)
 VALUES (?, ?, 'exited', 'idle', 'ws', 'p', 'a', 't', ?, ?, ?)`

func activeNoticeSessions(e *env, bot string) []string {
	return ptrs(e.strings("SELECT native_session_id FROM context_lost_notices WHERE bot_id = ? AND retired_at IS NULL ORDER BY created_at, rowid", bot))
}

func TestResumingASessionRetiresItsNoticeAndKeepsLegacyNotes(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("rpa", "claude")
	conv := e.conv(bot.ID)
	e.svc.systemNote(ctx, bot.ID, "⚠️ 接不回原本的對話（舊的），已經開了新的對話——前面的脈絡沒有帶過來。")
	e.exec("UPDATE messages SET created_at = '2026-10-01T00:00:00.000Z' WHERE conversation_id = ?", conv)
	e.exec(insertExitedRun, "run-old", bot.ID, "2026-10-03T02:27:05.470Z", "2026-10-04T00:19:32.795Z", "S")
	if err := e.svc.ContextLost(ctx, bot, "transcript_missing", sp("S")); err != nil {
		t.Fatal(err)
	}
	e.svc.systemNote(ctx, bot.ID, "Claude Code 已更新到 2.1.290")
	if n := len(e.systemNotes(conv)); n != 3 {
		t.Fatal(n)
	}
	e.svc.RetireContextLost(ctx, bot.ID, "OTHER")
	if n := len(e.systemNotes(conv)); n != 3 {
		t.Fatal(n)
	}
	e.svc.RetireContextLost(ctx, bot.ID, "S")
	left := e.systemNotes(conv)
	if len(left) != 2 || !strings.Contains(left[0], "（舊的）") || !strings.Contains(left[1], "已更新") {
		t.Fatalf("%q", left)
	}
	if e.seen("resync:context_lost_retired") != 1 {
		t.Fatal(e.events)
	}
}

func TestNoticeWithoutAFailedSessionIDIsNotGuessedFromHistory(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("rpa", "claude")
	conv := e.conv(bot.ID)
	e.exec(insertExitedRun, "run-old", bot.ID, "2026-10-04T01:00:00.000Z", "2026-10-04T01:10:00.000Z", "sess-A")
	if err := e.svc.ContextLost(ctx, bot, "no_session_id", nil); err != nil {
		t.Fatal(err)
	}
	sameList(t, activeNoticeSessions(e, bot.ID), []string{"<nil>"})
	e.svc.RetireContextLost(ctx, bot.ID, "sess-A")
	if n := len(e.systemNotes(conv)); n != 1 {
		t.Fatal("無法證明身份的通知保守保留", n)
	}
}

func TestRecoveringOlderSessionDoesNotRetireNewerSessionWarning(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("rpa", "claude")
	conv := e.conv(bot.ID)
	e.exec(insertExitedRun, "run-a", bot.ID, "2026-10-04T01:00:00.000Z", "2026-10-04T01:10:00.000Z", "sess-A")
	if err := e.svc.ContextLost(ctx, bot, "transcript_missing", sp("sess-A")); err != nil {
		t.Fatal(err)
	}
	e.exec(insertExitedRun, "run-b", bot.ID, "2026-10-04T02:00:00.000Z", "2026-10-04T02:10:00.000Z", "sess-B")
	if err := e.svc.ContextLost(ctx, bot, "transcript_missing", sp("sess-B")); err != nil {
		t.Fatal(err)
	}
	sameList(t, activeNoticeSessions(e, bot.ID), []string{"sess-A", "sess-B"})
	e.svc.RetireContextLost(ctx, bot.ID, "sess-A")
	if n := len(e.systemNotes(conv)); n != 1 {
		t.Fatal(n)
	}
	sameList(t, activeNoticeSessions(e, bot.ID), []string{"sess-B"})
	e.svc.RetireContextLost(ctx, bot.ID, "sess-B")
	if n := len(e.systemNotes(conv)); n != 0 {
		t.Fatal(n)
	}
	sameList(t, activeNoticeSessions(e, bot.ID), []string{})
}

func TestRecoveryInReverseChronologicalOrder(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("rpa", "claude")
	conv := e.conv(bot.ID)
	for _, s := range []string{"sess-A", "sess-B"} {
		if err := e.svc.ContextLost(ctx, bot, "transcript_missing", sp(s)); err != nil {
			t.Fatal(err)
		}
	}
	e.svc.RetireContextLost(ctx, bot.ID, "sess-B")
	if n := len(e.systemNotes(conv)); n != 1 {
		t.Fatal(n)
	}
	sameList(t, activeNoticeSessions(e, bot.ID), []string{"sess-A"})
	e.svc.RetireContextLost(ctx, bot.ID, "sess-A")
	if n := len(e.systemNotes(conv)); n != 0 {
		t.Fatal(n)
	}
}

func TestRepeatedFailuresForSameSessionRetireTogether(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("rpa", "claude")
	conv := e.conv(bot.ID)
	for _, c := range [][2]string{{"transcript_missing", "sess-A"}, {"resume_mismatch", "sess-A"}, {"transcript_missing", "sess-B"}} {
		if err := e.svc.ContextLost(ctx, bot, c[0], sp(c[1])); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(e.systemNotes(conv)); n != 3 {
		t.Fatal(n)
	}
	e.svc.RetireContextLost(ctx, bot.ID, "sess-A")
	sameList(t, activeNoticeSessions(e, bot.ID), []string{"sess-B"})
	e.svc.RetireContextLost(ctx, bot.ID, "sess-B")
	if n := len(e.systemNotes(conv)); n != 0 {
		t.Fatal(n)
	}
}

func TestContextLostWritesTheReasonAndPublishesTheMessage(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("rpa", "claude")
	if err := e.svc.ContextLost(context.Background(), bot, "unsupported_kind", sp("  ")); err != nil {
		t.Fatal(err)
	}
	notes := e.systemNotes(e.conv(bot.ID))
	if len(notes) != 1 || notes[0] != ContextLostPrefix+"（這個 CLI 種類不支援接續原生對話），已經開了新的對話——前面的脈絡沒有帶過來。" {
		t.Fatalf("%q", notes)
	}
	sameList(t, activeNoticeSessions(e, bot.ID), []string{"<nil>"})
	if n := e.count("SELECT COUNT(*) FROM messages WHERE id IN (SELECT message_id FROM context_lost_notices)"); n != 1 {
		t.Fatal(n)
	}
}
