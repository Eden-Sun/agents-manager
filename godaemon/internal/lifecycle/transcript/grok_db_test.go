package transcript

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const (
	sidA = "01a10187-dcbd-7702-8927-d12eab9fd583"
	sidB = "01a10187-dcb8-7f92-a98a-9391fc3210e1"
	sidC = "01a10187-dcbf-7000-9000-000000000001"
)

type activeEntry struct {
	sid string
	pid int64
}

func writeGrokSession(t *testing.T, home, cwd, sid, body string) {
	t.Helper()
	writeFile(t, filepath.Join(home, "sessions", strings.ReplaceAll(cwd, "/", "%2F"), sid, "chat_history.jsonl"), body)
}

func writeGrokActive(t *testing.T, home, cwd string, entries ...activeEntry) {
	t.Helper()
	list := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		list = append(list, map[string]any{"session_id": e.sid, "pid": e.pid, "cwd": cwd})
	}
	b, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, "active_sessions.json"), string(b))
}

func (f grokFixture) useHome(home string) {
	f.host.site = Site{Host: "local", Files: localfs.New(), Exec: fakeExec{}}
	f.host.home = home
}

func (f grokFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), sql, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f grokFixture) addRun(t *testing.T, id, botID string, native *string) {
	t.Helper()
	if err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		run := db.NewRun(id, botID, "running", "2026-01-01T00:00:00Z")
		run.Adopted = 1
		run.NativeSessionID = native
		return db.Insert(context.Background(), q, &run)
	}); err != nil {
		t.Fatal(err)
	}
}

func (f grokFixture) messageCount(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*) FROM messages WHERE conversation_id = ?`, f.convID)
}

func (f grokFixture) syncRun(t *testing.T, runID string) Synced {
	t.Helper()
	got, err := f.env.Sync(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestWithoutASessionNothingIsStored(t *testing.T) {
	cwd := "/w"
	f := newGrokFixture(t, &cwd)
	home := t.TempDir()
	f.useHome(home)
	if got := f.syncRun(t, f.runID); !got.Unavailable {
		t.Fatalf("without a session the run is unavailable: %+v", got)
	}
	if n := f.messageCount(t); n != 0 {
		t.Fatalf("nothing may be stored without a session: %d", n)
	}
}

func TestSeveralGrokSessionsInOneCwdEachPaneReadsItsOwn(t *testing.T) {
	cwd := "/w"
	f := newGrokFixture(t, &cwd)
	home := t.TempDir()
	f.useHome(home)
	writeGrokSession(t, home, cwd, sidB, fixture(t, "grok-1.0.46-chat_history-compacted.jsonl"))
	writeGrokSession(t, home, cwd, sidA, fixture(t, "grok-1.0.46-chat_history.jsonl"))
	writeGrokSession(t, home, cwd, sidC, fixture(t, "grok-1.0.46-chat_history-compacted.jsonl"))
	writeGrokActive(t, home, cwd, activeEntry{sidB, 1}, activeEntry{sidA, 4242}, activeEntry{sidC, 2})
	f.exec(t, `UPDATE runs SET pane_id = 'pane-1' WHERE id = ?`, f.runID)
	f.host.pids = map[string][]int32{f.runID: {4242}}

	got := f.syncRun(t, f.runID)
	if got.Unavailable || got.Imported != 2 || got.Pending != nil {
		t.Fatalf("%+v", got)
	}
	if s := f.text(t, `SELECT native_session_id FROM runs WHERE id = ?`, f.runID); s != sidA {
		t.Fatalf("pane 1 bound %q", s)
	}

	second := "run-2"
	if err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		bot := db.NewBot("bot-2", "p1", "b2", "grok", "h-b2", "t0")
		bot.InjectHooks = 0
		bot.Cwd = &cwd
		return db.Insert(context.Background(), q, &bot)
	}); err != nil {
		t.Fatal(err)
	}
	f.addRun(t, second, "bot-2", nil)
	f.exec(t, `UPDATE runs SET pane_id = 'pane-2' WHERE id = ?`, second)
	f.host.pids[second] = []int32{2}
	if got := f.syncRun(t, second); got.Unavailable {
		t.Fatalf("pane 2: %+v", got)
	}
	if s := f.text(t, `SELECT native_session_id FROM runs WHERE id = ?`, second); s != sidC {
		t.Fatalf("pane 2 bound %q, want its own session %s", s, sidC)
	}
}

func TestAReusedPromptIndexStillRecordsTheNewQuestion(t *testing.T) {
	cwd := "/w"
	f := newGrokFixture(t, &cwd)
	home := t.TempDir()
	f.useHome(home)
	writeGrokActive(t, home, cwd, activeEntry{sidA, 1})
	f.exec(t, `UPDATE runs SET native_session_id = ? WHERE id = ?`, sidA, f.runID)
	idx := uint64(0)
	writeGrokSession(t, home, cwd, sidA, oneExchange(&idx, "舊的第一問", "舊回覆"))
	if got := f.syncRun(t, f.runID); got.Imported != 1 {
		t.Fatalf("%+v", got)
	}
	writeGrokSession(t, home, cwd, sidA, oneExchange(&idx, "壓縮後全新的一問", "新回覆"))
	if got := f.syncRun(t, f.runID); got.Imported != 1 || got.Pending != nil {
		t.Fatalf("reused index must still record the new question: %+v", got)
	}
	for _, want := range []string{"舊的第一問", "壓縮後全新的一問"} {
		if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE role = 'user' AND content = ?`, want); n != 1 {
			t.Fatalf("%s recorded %d times", want, n)
		}
	}
}

func TestAReusedPidDoesNotImportASessionAnotherRunHolds(t *testing.T) {
	cwd := "/w"
	f := newGrokFixture(t, &cwd)
	home := t.TempDir()
	f.useHome(home)
	writeGrokSession(t, home, cwd, sidA, fixture(t, "grok-1.0.46-chat_history.jsonl"))
	writeGrokActive(t, home, cwd, activeEntry{sidA, 4242})
	f.exec(t, `UPDATE runs SET pane_id = 'pane-1' WHERE id = ?`, f.runID)
	f.host.pids = map[string][]int32{f.runID: {4242}}

	other := "other-bot"
	if err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		bot := db.NewBot(other, "p1", "other", "grok", "h-other", "t0")
		bot.InjectHooks = 0
		if err := db.Insert(context.Background(), q, &bot); err != nil {
			return err
		}
		native := sidA
		run := db.NewRun("other-run", other, "running", "2026-01-01T00:00:00Z")
		run.Adopted = 1
		run.NativeSessionID = &native
		return db.Insert(context.Background(), q, &run)
	}); err != nil {
		t.Fatal(err)
	}

	if got := f.syncRun(t, f.runID); !got.Unavailable {
		t.Fatalf("a session another run holds must not be imported: %+v", got)
	}
	if n := f.messageCount(t); n != 0 {
		t.Fatalf("another bot's conversation leaked into this one: %d", n)
	}
	if s := f.text(t, `SELECT COALESCE(native_session_id, '') FROM runs WHERE id = ?`, f.runID); s == sidA {
		t.Fatal("run must not bind the session another run holds")
	}
}

func unrelatedWriterHook(t *testing.T, f grokFixture, point string) (waited *bool, finished chan error, hook func(string, string)) {
	t.Helper()
	ctx := context.Background()
	finished = make(chan error, 1)
	w := false
	waited = &w
	hook = func(p, turnID string) {
		if p != point {
			return
		}
		go func() {
			finished <- f.store.Write(ctx, func(q db.CoreConn) error {
				_, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: f.convID, Role: "assistant", Content: "無關的寫入", Source: "hook"})
				return err
			})
		}()
		time.Sleep(100 * time.Millisecond)
		select {
		case err := <-finished:
			t.Errorf("unrelated writer finished inside the import (err=%v)", err)
		default:
			*waited = true
		}
	}
	return waited, finished, hook
}

func TestAnUnrelatedWriterBetweenTheReplyReadAndTheImportDoesNotFailIt(t *testing.T) {
	cwd := "/w"
	f := newGrokFixture(t, &cwd)
	home := t.TempDir()
	f.useHome(home)
	fresh := fixture(t, "grok-1.0.46-chat_history.jsonl")
	writeGrokSession(t, home, cwd, sidA, fresh)
	writeGrokActive(t, home, cwd, activeEntry{sidA, 1})
	f.exec(t, `UPDATE runs SET native_session_id = ? WHERE id = ?`, sidA, f.runID)
	want := ParseChatHistory(fresh)

	f.turn(t, "tid", "completed_fallback", want[0].Prompt, "terminal_fallback")
	f.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := messages.InsertTx(context.Background(), q, messages.NewMessage{ConversationID: f.convID, TurnID: strp("tid"), Role: "assistant", Content: "我先讀…", Source: "terminal_fallback", Incomplete: true})
		return err
	})
	waited, finished, hook := unrelatedWriterHook(t, f, "grok_transcript_after_reply_read")
	f.env.Hook = hook

	if got := f.syncRun(t, f.runID); got.Unavailable || got.Imported != 2 {
		t.Fatalf("an unrelated writer must not make the import fail: %+v", got)
	}
	if err := <-finished; err != nil {
		t.Fatalf("the unrelated write failed: %v", err)
	}
	if !*waited {
		t.Fatal("hook did not run")
	}
	if s := f.text(t, `SELECT content || '|' || source FROM messages WHERE turn_id = 'tid' AND role = 'assistant'`); s != *want[0].Reply+"|transcript" {
		t.Fatalf("reply %q", s)
	}
	if s := f.text(t, `SELECT status FROM turns WHERE id = 'tid'`); s != "completed" {
		t.Fatalf("status %q", s)
	}
}

func TestAnUnrelatedWriterBetweenTheReplayStatusReadAndTheReplyDoesNotLoseIt(t *testing.T) {
	cwd := "/w"
	f := newGrokFixture(t, &cwd)
	home := t.TempDir()
	f.useHome(home)
	prompt := "第一問的原文，壓縮後不帶 index"
	idx := uint64(0)
	writeGrokSession(t, home, cwd, sidA, oneExchange(&idx, prompt, "第一問的回覆"))
	writeGrokActive(t, home, cwd, activeEntry{sidA, 1})
	f.exec(t, `UPDATE runs SET native_session_id = ? WHERE id = ?`, sidA, f.runID)
	if got := f.syncRun(t, f.runID); got.Imported != 1 {
		t.Fatalf("%+v", got)
	}
	turnID := f.text(t, `SELECT id FROM turns WHERE conversation_id = ? AND native_turn_id IS NOT NULL`, f.convID)
	f.exec(t, `DELETE FROM messages WHERE turn_id = ? AND role = 'assistant'`, turnID)
	writeGrokSession(t, home, cwd, sidA, oneExchange(nil, prompt, "第一問的回覆"))
	waited, finished, hook := unrelatedWriterHook(t, f, "grok_transcript_after_replay_status_read")
	f.env.Hook = hook

	if got := f.syncRun(t, f.runID); got.Unavailable || got.Imported != 1 {
		t.Fatalf("an unrelated writer must not make the import fail: %+v", got)
	}
	if err := <-finished; err != nil {
		t.Fatalf("the unrelated write failed: %v", err)
	}
	if !*waited {
		t.Fatal("hook did not run")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE turn_id = ? AND role = 'assistant' AND content = '第一問的回覆'`, turnID); n != 1 {
		t.Fatalf("the reply was lost: %d", n)
	}
}

func TestRunUserPromptsLookupSeeksTurnsByRunAndNeverScansMessages(t *testing.T) {
	cwd := "/w"
	f := newGrokFixture(t, &cwd)
	var details []string
	err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+runUserPromptsSQL, f.runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, notused int64
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				return err
			}
			details = append(details, detail)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := fmt.Sprint(details)
	if !anyPrefix(details, "SEARCH t USING INDEX turns_run_time (run_id=?)") || !anyPrefix(details, "SEARCH m USING INDEX messages_turn (turn_id=?)") {
		t.Fatalf("plan must seek by run and by turn: %s", joined)
	}
	if anyPrefix(details, "SCAN") {
		t.Fatalf("plan must not scan messages or turns: %s", joined)
	}
}

func anyPrefix(details []string, prefix string) bool {
	for _, d := range details {
		if strings.HasPrefix(d, prefix) {
			return true
		}
	}
	return false
}

func TestAResumedHooklessGrokChecksTheSessionItBound(t *testing.T) {
	for _, tc := range []struct{ expected, outcome string }{{sidA, "verified"}, {"01OTHERSESSIONXXXXXXXXXXXX", "mismatch"}} {
		cwd := "/w"
		f := newGrokFixture(t, &cwd)
		home := t.TempDir()
		f.useHome(home)
		writeGrokSession(t, home, cwd, sidA, fixture(t, "grok-1.0.46-chat_history.jsonl"))
		writeGrokActive(t, home, cwd, activeEntry{sidA, 1})
		f.exec(t, `UPDATE runs SET native_session_id = ?, resume_session_id = ? WHERE id = ?`, sidA, tc.expected, f.runID)
		if got := f.syncRun(t, f.runID); got.Unavailable {
			t.Fatalf("%s: %+v", tc.outcome, got)
		}
		var pending, got *string
		if err := f.store.Read(func(q db.CoreConn) error {
			_, err := queryOne(context.Background(), q, `SELECT resume_session_id, resume_outcome FROM runs WHERE id = ?`, []any{f.runID}, &pending, &got)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if pending != nil || got == nil || *got != tc.outcome {
			t.Fatalf("expected %s: pending=%v outcome=%v", tc.outcome, pending, got)
		}
	}
}
