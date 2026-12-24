package hookproc

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
)

func strp(s string) *string { return &s }

func (e env) turnRow(id string) db.Turn {
	e.t.Helper()
	var out db.Turn
	if err := e.p.read(func(q db.CoreConn) error {
		t, err := db.Fetch[db.Turn](ctx, q, id)
		if err != nil {
			return err
		}
		out = *t
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e env) fill(turn db.Turn, text string, session, turnID, event *string, sameTurn bool) error {
	e.t.Helper()
	return e.p.fillOrDropLateHook(ctx, turn, text, lateKeys{session: session, turn: turnID, event: event}, sameTurn)
}

func (e env) unknown(id, run, conv, origin, prompt string) {
	e.t.Helper()
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, prompt_text, delivery, created_at)
VALUES (?,?,?,?,'in_flight',?,'unknown',?)`, id, conv, run, origin, prompt, e.ago(0))
}

func (e env) nativeIDs(turn string) string {
	return e.one("SELECT COALESCE(native_session_id,'-') || '|' || COALESCE(native_turn_id,'-') FROM turns WHERE id=?", turn)
}

func (e env) sourceEvent(turn string) string {
	return e.one("SELECT COALESCE(source_event_id,'-') FROM turns WHERE id=?", turn)
}

func TestTheTranscriptUserTextDropsTheCLIPastedContentWrapper(t *testing.T) {
	t.Parallel()
	e := setup(t)
	raw, err := os.ReadFile(filepath.Join("testdata", "claude_2.1.278_pasted_content.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	log := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(log[:2], "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.p.lastTranscriptUserText(ctx, path); got == nil || *got != "請只回覆 OK 兩個字母，不要多說任何其他的話，也不要使用任何工具。" {
		t.Fatal("first", got)
	}
	if err := os.WriteFile(path, []byte(strings.Join(log[8:], "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.p.lastTranscriptUserText(ctx, path); got == nil || *got != `這段文字裡有字面的 <pasted_content id="1234">x</pasted_content id="1234"> 標籤，請只回覆 OK 兩個字母。` {
		t.Fatal("escaped literal tag", got)
	}
}

func TestARemoteLateHookIsMatchedByWhenItFired(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql(`INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, completed_at)
VALUES ('t1','cc','external','completed_fallback','ok','2026-10-01T16:54:43.000Z','2026-10-01T16:55:00.000Z')`)
	turn := e.turnRow("t1")
	if ok, err := e.p.firedWithin(ctx, turn, strp("2026-10-01T17:05:39Z")); err != nil || !ok {
		t.Fatal("fired after the turn started with nothing between", ok, err)
	}
	if ok, _ := e.p.firedWithin(ctx, turn, strp("2026-10-01T16:50:00Z")); ok {
		t.Fatal("fired before the turn belongs to the previous turn")
	}
	if ok, _ := e.p.firedWithin(ctx, turn, nil); ok {
		t.Fatal("no time means no evidence")
	}
	e.sql(`INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('t2','cc','external','in_flight','ok','2026-10-01T17:00:00.000Z')`)
	if ok, _ := e.p.firedWithin(ctx, turn, strp("2026-10-01T17:05:39Z")); ok {
		t.Fatal("another turn opened in between: cannot tell which turn it belongs to")
	}
}

func TestALateHookWithEvidenceReplacesTheFallbackReplyInPlace(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rc", "cc", "web", "x")
	e.say("fb", "cc", "f", "assistant", "最後一段\n\n✻ Crunched for 40s · done 17:02", "terminal_fallback")
	if err := e.fill(e.turnRow("f"), "hook 原文", strp("s1"), strp("n1"), nil, false); err != nil {
		t.Fatal(err)
	}
	if e.one("SELECT source FROM messages WHERE id='fb'") != "terminal_fallback" {
		t.Fatal("no evidence must not replace")
	}
	if err := e.fill(e.turnRow("f"), "第一段\n\n最後一段", strp("s1"), strp("n1"), nil, true); err != nil {
		t.Fatal(err)
	}
	if got := e.one("SELECT content || '|' || source || '|' || incomplete FROM messages WHERE id='fb'"); got != "第一段\n\n最後一段|hook|0" {
		t.Fatal("same id now holds the hook text", got)
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id='f' AND role='assistant'") != "1" || e.status("f") != "completed" {
		t.Fatal("must stay one reply and complete", e.status("f"))
	}
	if err := e.fill(e.turnRow("f"), "又一份", strp("s1"), strp("n1"), nil, true); err != nil {
		t.Fatal(err)
	}
	if e.replies("f") != "第一段\n\n最後一段" {
		t.Fatal("a second hook must not overwrite", e.replies("f"))
	}
}

func TestALateHookNeverOverwritesTheDedupKeyOfATurnAlreadyClosed(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rc", "cc", "web", "x")
	stale := e.turnRow("f")
	e.sql("UPDATE turns SET status='completed', native_session_id='s0', native_turn_id='n0' WHERE id='f'")
	if err := e.fill(stale, "晚到的另一則", strp("s1"), strp("n1"), nil, true); err != nil {
		t.Fatal(err)
	}
	if e.nativeIDs("f") != "s0|n0" {
		t.Fatal("dedup key of a closed turn was overwritten", e.nativeIDs("f"))
	}
}

func TestADroppedLateHookThatMayBelongElsewhereDoesNotStampItsIDsOnTheTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rc", "cc", "web", "x")
	e.say("fb", "cc", "f", "assistant", "備援抓的回覆", "terminal_fallback")
	if err := e.fill(e.turnRow("f"), "別回合的回覆", strp("s-other"), strp("n-other"), nil, false); err != nil {
		t.Fatal(err)
	}
	if e.nativeIDs("f") != "-|-" {
		t.Fatal("dropped hook must not leave keys", e.nativeIDs("f"))
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id='f' AND role='assistant'") != "1" {
		t.Fatal("one reply")
	}
}

func TestALateHookRecordsItsInboxEventIDWhereverItRecordsItsNativeIDs(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("fill", "rc", "cc", "web", "x")
	if err := e.fill(e.turnRow("fill"), "遲到的回覆", strp("s1"), strp("n1"), strp("ev-fill"), true); err != nil {
		t.Fatal(err)
	}
	if e.nativeIDs("fill") != "s1|n1" || e.sourceEvent("fill") != "ev-fill" {
		t.Fatal("fill path", e.nativeIDs("fill"), e.sourceEvent("fill"))
	}

	e.fallback("replace", "rc", "cc", "web", "x")
	e.say("rfb", "cc", "replace", "assistant", "備援抓的回覆", "terminal_fallback")
	if err := e.fill(e.turnRow("replace"), "hook 原文", strp("s2"), strp("n2"), strp("ev-replace"), true); err != nil {
		t.Fatal(err)
	}
	if e.nativeIDs("replace") != "s2|n2" || e.sourceEvent("replace") != "ev-replace" {
		t.Fatal("replace path", e.nativeIDs("replace"), e.sourceEvent("replace"))
	}

	e.fallback("kept", "rc", "cc", "web", "x")
	e.say("kfb", "cc", "kept", "assistant", "hook 先到的回覆", "hook")
	if err := e.fill(e.turnRow("kept"), "又一份", strp("s3"), strp("n3"), strp("ev-kept"), true); err != nil {
		t.Fatal(err)
	}
	if e.nativeIDs("kept") != "s3|n3" || e.sourceEvent("kept") != "ev-kept" {
		t.Fatal("kept path", e.nativeIDs("kept"), e.sourceEvent("kept"))
	}

	e.fallback("foreign", "rc", "cc", "web", "x")
	e.say("ffb", "cc", "foreign", "assistant", "備援抓的回覆", "terminal_fallback")
	if err := e.fill(e.turnRow("foreign"), "別回合的回覆", strp("s4"), strp("n4"), strp("ev-foreign"), false); err != nil {
		t.Fatal(err)
	}
	if e.nativeIDs("foreign") != "-|-" || e.sourceEvent("foreign") != "-" {
		t.Fatal("foreign path must not record keys or event", e.nativeIDs("foreign"), e.sourceEvent("foreign"))
	}
}

func TestALateHookFillsAFallbackTurnThatHasNoReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rk", "ck", "web", "x")
	if err := e.fill(e.turnRow("f"), "側欄那組徽章已收齊，cdcf165 已推", strp("s1"), strp("n1"), nil, false); err != nil {
		t.Fatal(err)
	}
	if e.status("f") != "completed" || e.one("SELECT native_turn_id FROM turns WHERE id='f'") != "n1" {
		t.Fatal("evidence completes the turn and keeps the native id", e.status("f"))
	}
	if e.replies("f") != "側欄那組徽章已收齊，cdcf165 已推" {
		t.Fatal("reply", e.replies("f"))
	}
	if err := e.fill(e.turnRow("f"), "第二份回覆", strp("s1"), strp("n1"), nil, false); err != nil {
		t.Fatal(err)
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id='f' AND role='assistant'") != "1" {
		t.Fatal("must not become two replies")
	}
}

// armForeignWriter is the Go side of the Rust arm_foreign_writer: at `point` for `key` another
// connection tries BEGIN IMMEDIATE without waiting and records whether it got the write lock.
// The write transaction is IMMEDIATE, so while it is open the other writer must be refused.
func armForeignWriter(e env, point, key string) func() *bool {
	e.t.Helper()
	file := e.one("SELECT file FROM pragma_database_list WHERE name='main'")
	var seen *bool
	prev := e.p.race
	e.p.race = func(p, id string) {
		prev(p, id)
		if p != point || id != key || seen != nil {
			return
		}
		w := foreignWriteWithoutWaiting(e.t, file)
		seen = &w
	}
	return func() *bool { return seen }
}

func foreignWriteWithoutWaiting(t *testing.T, file string) bool {
	t.Helper()
	other, err := sql.Open("sqlite", "file:"+file+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, stmt := range []string{
		"BEGIN IMMEDIATE",
		"CREATE TABLE IF NOT EXISTS am_test_foreign_writes (at TEXT NOT NULL)",
		"INSERT INTO am_test_foreign_writes (at) VALUES ('x')",
		"COMMIT",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			conn.ExecContext(ctx, "ROLLBACK")
			return false
		}
	}
	return true
}

func TestAnUnrelatedWriterBetweenTheReplyCountAndTheFillDoesNotLoseTheLateReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rc", "cc", "web", "x")
	wrote := armForeignWriter(e, "late_hook_after_reply_count", "f")
	if err := e.fill(e.turnRow("f"), "late reply", strp("s1"), strp("n1"), nil, false); err != nil {
		t.Fatal("an unrelated writer must not make the late hook fail", err)
	}
	if got := wrote(); got == nil || *got {
		t.Fatal("the fill holds the write lock from its read on; the other writer waits", got)
	}
	if e.status("f") != "completed" || e.replies("f") != "late reply" {
		t.Fatal(e.status("f"), e.replies("f"))
	}
}

func TestUnreadableLateHookMessageOwnerRollsBackUntilRetry(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rk", "ck", "web", "x")
	turn := e.turnRow("f")
	e.sql("ALTER TABLE conversations RENAME COLUMN bot_id TO gone")
	first := e.fill(turn, "late reply", strp("s1"), strp("n1"), nil, false)
	e.sql("ALTER TABLE conversations RENAME COLUMN gone TO bot_id")
	if first == nil {
		t.Fatal("an unreadable owner must return a retryable error")
	}
	if e.count("message k assistant") != 0 {
		t.Fatal("the failed attempt must not announce a message", e.log.all())
	}
	if e.status("f") != "completed_fallback" || e.nativeIDs("f") != "-|-" || e.one("SELECT COUNT(*) FROM messages WHERE turn_id='f' AND role='assistant'") != "0" {
		t.Fatal("failed owner lookup rolls back status, ids and reply", e.status("f"), e.nativeIDs("f"))
	}
	if err := e.fill(turn, "late reply", strp("s1"), strp("n1"), nil, false); err != nil {
		t.Fatal(err)
	}
	if e.count("message k assistant") != 1 {
		t.Fatal("the replay announces exactly one message", e.log.all())
	}
}

func TestAnEmptyLateHookChangesNothingButTheNativeIDs(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rk", "ck", "web", "x")
	if err := e.fill(e.turnRow("f"), "   ", strp("s2"), strp("n2"), nil, false); err != nil {
		t.Fatal(err)
	}
	if e.status("f") != "completed_fallback" {
		t.Fatal("an empty hook must not complete the turn", e.status("f"))
	}
}

func TestAClippedScrapedPromptIsUpgradedToTheHooksFullText(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "external", "")
	clipped := "請問我兩題，第二題 header『功能』請設 multiSelect:"
	full := "請問我兩題，第二題 header『功能』請設 multiSelect: true，四個選項。問完就停著等我回答。"
	e.say("m", "cc", "t1", "user", clipped, "terminal_fallback")
	var got *db.Message
	var err error
	e.p.write(ctx, func(q db.CoreConn) error {
		got, err = upgradeClippedUserMessage(ctx, q, "t1", full)
		return err
	})
	if err != nil || got == nil || got.Content != full || got.Source != "hook" {
		t.Fatal("upgrade", got, err)
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='user'") != "1" {
		t.Fatal("upgrade, not a second row")
	}
	e.p.write(ctx, func(q db.CoreConn) error {
		got, err = upgradeClippedUserMessage(ctx, q, "t1", "完全不同的一句")
		return err
	})
	if err != nil || got != nil {
		t.Fatal("a non-prefix must not upgrade", got, err)
	}
	if e.users("t1") != full {
		t.Fatal("content", e.users("t1"))
	}
}

func TestAClippedPromptUpgradeIsPushedToTheWeb(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rx", "cx", "external", "")
	full := "請問我兩題，第二題 header『功能』請設 multiSelect: true，四個選項。問完就停著等我回答。"
	e.say("echo", "cx", "t1", "user", "請問我兩題，第二題 header『功能』請設 multiSelect:", "terminal_fallback")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"turn-z","input-messages":["`+full+`"],"last-assistant-message":"hook reply"}`)
	if e.count("message x user") != 1 {
		t.Fatal("the upgraded echo must be pushed again", e.log.all())
	}
}

func TestCodexEmptyCompletionWithMatchingNativeTurnWaitsForFallback(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rx", "cx", "web", "test prompt")
	e.sql("UPDATE turns SET delivery='ok', native_turn_id='native-2026' WHERE id='t1'")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"native-2026","input-messages":["test prompt"],"last-assistant-message":""}`)
	if e.status("t1") != "in_flight" {
		t.Fatal("empty Codex hook must leave the turn for typed rollout recovery", e.status("t1"))
	}
}

func TestCodexNonemptyCompletionStillFinishesMatchingTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rx", "cx", "web", "test prompt")
	e.sql("UPDATE turns SET delivery='ok', native_turn_id='native-2026' WHERE id='t1'")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"native-2026","input-messages":["test prompt"],"last-assistant-message":"hook reply"}`)
	if e.status("t1") != "completed" {
		t.Fatal(e.status("t1"), e.log.all())
	}
}

func TestCodexEmptyCompletionAlreadyBoundToSessionRearmsPoller(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rx", "cx", "web", "test prompt")
	e.sql("UPDATE turns SET delivery='ok', native_turn_id='native-2026', native_session_id='thread-x' WHERE id='t1'")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"native-2026","input-messages":["test prompt"],"last-assistant-message":""}`)
	if e.status("t1") != "in_flight" || !e.log.has("progress rx") {
		t.Fatal(e.status("t1"), e.log.all())
	}
}

func TestAHookAnsweringAnotherPromptDoesNotClaimTheUnknownTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rx", "cx", "web", "echo a b")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"turn-z","input-messages":["echo ab"],"last-assistant-message":"hook reply"}`)
	if e.status("t1") != "in_flight" || e.one("SELECT delivery FROM turns WHERE id='t1'") != "unknown" {
		t.Fatal("the original turn must be left untouched", e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.origin='external' AND m.role='user' AND m.content='echo ab'") != "1" {
		t.Fatal("the answer is recorded on one external turn")
	}
}

func TestAHookAnsweringTheSamePromptStillResolvesTheUnknownTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rx", "cx", "web", "跑一次   測試")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"turn-z","input-messages":["跑一次 測試"],"last-assistant-message":"hook reply"}`)
	if e.status("t1") != "completed" || e.one("SELECT delivery FROM turns WHERE id='t1'") != "ok" {
		t.Fatal(e.status("t1"), e.one("SELECT delivery FROM turns WHERE id='t1'"))
	}
}

func TestWithoutAnInboxEventIDNothingIsDeduplicatedByTheNewKey(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("c", "claude", `{"hook_event_name":"Stop","last_assistant_message":"一"}`)
	e.send("c", "claude", `{"hook_event_name":"Stop","last_assistant_message":"二"}`)
	if e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc'") != "2" {
		t.Fatal("two independent events without identity are two turns")
	}
	if e.one("SELECT COUNT(*) FROM turns WHERE source_event_id IS NOT NULL") != "0" {
		t.Fatal("no event id stamped")
	}
}

type remoteHost struct{ fakeHost }

func (remoteHost) LocalTranscriptAllowed(context.Context, db.Bot, string) bool { return false }

func TestARemoteStopThatCarriesTheUsersTextReplacesTheFallbackReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("t1", "rc", "cc", "web", "現在部 demo")
	e.say("fb", "cc", "t1", "assistant", "Bash(herdr agent get …)", "terminal_fallback")
	stop := func(session, carried string) string {
		p := `{"hook_event_name":"Stop","session_id":"` + session + `","prompt_id":"` + session + `-p","transcript_path":"/Users/me/.claude/projects/x/s.jsonl","last_assistant_message":"已經交給 memleak 排查，先看這幾點"`
		if carried != "" {
			p += `,"agm_user_text":"` + carried + `"`
		}
		return p + "}"
	}
	e.send("c", "claude", stop("s1", ""))
	if e.one("SELECT source FROM messages WHERE id='fb'") != "terminal_fallback" || e.status("t1") != "completed_fallback" {
		t.Fatal("no evidence must not replace", e.status("t1"))
	}
	e.sql("UPDATE turns SET native_session_id=NULL, native_turn_id=NULL WHERE id='t1'")
	e.send("c", "claude", stop("s2", "完全不同的另一句話"))
	if e.one("SELECT source FROM messages WHERE id='fb'") != "terminal_fallback" {
		t.Fatal("a different sentence must not replace")
	}
	e.sql("UPDATE turns SET native_session_id=NULL, native_turn_id=NULL WHERE id='t1'")
	e.send("c", "claude", stop("s3", "現在部 demo"))
	if got := e.one("SELECT content || '|' || source FROM messages WHERE id='fb'"); got != "已經交給 memleak 排查，先看這幾點|hook" {
		t.Fatal("replaced in place", got)
	}
	if e.status("t1") != "completed" {
		t.Fatal(e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='assistant'") != "1" {
		t.Fatal("this turn must not become two replies")
	}
}

func TestARemoteStopNeverReadsALocalFileAtItsTranscriptPath(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.p.Host = remoteHost{*e.host}
	e.sql("UPDATE projects SET host='remote-test' WHERE id='p'")
	e.turn("t1", "rc", "cc", "web", "預期 prompt")
	e.sql("UPDATE turns SET delivery='unknown' WHERE id='t1'")
	e.host.dir = t.TempDir()
	path := filepath.Join(e.host.dir, "remote.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"role":"user","content":"LOCAL-ONLY-TRANSCRIPT-9274"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"remote-session","prompt_id":"remote-turn","transcript_path":"`+path+`","last_assistant_message":"remote reply"}`)
	if n := e.one("SELECT COUNT(*) FROM messages WHERE content LIKE '%LOCAL-ONLY-TRANSCRIPT-9274%'"); n != "0" {
		t.Fatal("the daemon host's file at the same path must not be read as the remote transcript", n)
	}
	if e.status("t1") != "completed" || e.one("SELECT delivery FROM turns WHERE id='t1'") != "ok" {
		t.Fatal("without a readable remote transcript the original turn is claimed by the old rule", e.status("t1"))
	}
}

func TestAcceptedProviderCaseVariantsStillProcessStopEvents(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rc", "cc", "web", "prompt")
	e.send("c", "Claude", `{"hook_event_name":"Stop","session_id":"case-session","prompt_id":"case-turn","last_assistant_message":"case reply"}`)
	if e.status("t1") != "completed" || e.one("SELECT delivery FROM turns WHERE id='t1'") != "ok" {
		t.Fatal(e.status("t1"), e.log.all())
	}
}

func TestAFIFOHookTranscriptDoesNotBlockStopProcessing(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rc", "cc", "web", "prompt")
	e.host.dir = t.TempDir()
	path := filepath.Join(e.host.dir, "blocked.jsonl")
	if out, err := exec.Command("mkfifo", path).CombinedOutput(); err != nil {
		t.Skip("mkfifo unavailable", string(out), err)
	}
	body := body(t, "c", "claude", `{"hook_event_name":"Stop","session_id":"fifo-session","prompt_id":"fifo-turn","transcript_path":"`+path+`","last_assistant_message":"done"}`)
	done := make(chan error, 1)
	go func() { done <- e.p.Process(ctx, body) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		if w, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			w.Close()
		}
		t.Fatal("FIFO path held Stop processing for over three seconds")
	}
	if e.status("t1") != "completed" {
		t.Fatal(e.status("t1"))
	}
}

func TestACompactSummaryAtTheTranscriptTailDoesNotHideThePromptFromTheStop(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rc", "cc", "web", "做完那份長任務")
	e.host.dir = t.TempDir()
	path := filepath.Join(e.host.dir, "compact.jsonl")
	rows := `{"type":"user","uuid":"u1","message":{"role":"user","content":"做完那份長任務"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"做完了"}],"stop_reason":"end_turn"}}
{"type":"user","uuid":"s1","isCompactSummary":true,"isVisibleInTranscriptOnly":true,"message":{"role":"user","content":"This session is being continued from a previous conversation that ran out of context. Summary: ..."}}
`
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"compact-session","prompt_id":"compact-turn","transcript_path":"`+path+`","last_assistant_message":"做完了"}`)
	if e.status("t1") != "completed" {
		t.Fatal("the original turn is claimed", e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc' AND origin='external'") != "0" {
		t.Fatal("no external turn")
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE role='user' AND content LIKE 'This session is being continued%'") != "0" {
		t.Fatal("the summary must not become a user message")
	}
}

type recHost struct {
	fakeHost
	events *[]map[string]any
}

func (h recHost) Emit(ctx context.Context, event string, data map[string]any) {
	h.fakeHost.Emit(ctx, event, data)
	if event == "hook_fenced" {
		*h.events = append(*h.events, data)
	}
}

func TestARunStartedBeforeARepointCannotTouchTheRepointedHost(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE runs SET host='repoint', host_generation=1 WHERE id='rc'")
	e.sql("UPDATE projects SET host='repoint' WHERE id='p'")
	e.turn("t1", "rc", "cc", "web", "改指前問的")
	now := int64(2)
	e.host.epoch = &now
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-a","prompt_id":"p-a","last_assistant_message":"改指前的回覆"}`)
	if e.status("t1") != "in_flight" {
		t.Fatal("a Stop from before the repoint must not close the turn", e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE role='assistant'") != "0" {
		t.Fatal("the previous host generation's reply must not land in the conversation")
	}
	if !e.log.has("hook_fenced host_generation") {
		t.Fatal(e.log.all())
	}
}

func TestASameMachineReconfigureOrReconnectKeepsTheRunHooks(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE runs SET host='mac_builder', host_generation=1, native_session_id='s-mac' WHERE id='rc'")
	e.sql("UPDATE projects SET host='mac_builder' WHERE id='p'")
	epoch := int64(1)
	e.host.epoch = &epoch
	e.turn("first", "rc", "cc", "web", "第一句")
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-mac","prompt_id":"p-1","last_assistant_message":"第一則的回覆"}`)
	if e.status("first") != "completed" || e.replies("first") != "第一則的回覆" || e.one("SELECT source FROM messages WHERE turn_id='first' AND role='assistant'") != "hook" {
		t.Fatal("the first stop must complete with the hook text", e.status("first"), e.replies("first"))
	}
	e.turn("second", "rc", "cc", "web", "第二句")
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-mac","prompt_id":"p-2","last_assistant_message":"第二則的回覆"}`)
	if e.status("second") != "completed" || e.replies("second") != "第二則的回覆" || e.one("SELECT source FROM messages WHERE turn_id='second' AND role='assistant'") != "hook" {
		t.Fatal("the second stop must complete with the hook text", e.status("second"), e.replies("second"))
	}
}

func TestALateStopFromThePreviousRunCannotTouchTheNewRunsTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var events []map[string]any
	e.p.Host = recHost{fakeHost: *e.host, events: &events}
	e.sql("UPDATE runs SET state='exited', agent_status='unknown', native_session_id='s-old', ended_at=? WHERE id='rc'", e.ago(0))
	e.turn("old", "rc", "cc", "web", "上一代問的")
	e.sql("UPDATE turns SET status='failed', completed_at=? WHERE id='old'", e.ago(0))
	e.sql("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('new','c','running','working','pane-new',?)", e.ago(0))
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at)
VALUES ('newturn','cc','new','web','in_flight','ok','這一代問的',?)`, e.ago(0))
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-old","prompt_id":"p-old","last_assistant_message":"上一代的回覆"}`)
	if e.status("newturn") != "in_flight" || e.one("SELECT native_session_id FROM turns WHERE id='newturn'") != "" {
		t.Fatal("the previous run's stop must not touch this run's turn", e.status("newturn"))
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE role='assistant'") != "0" {
		t.Fatal("the previous run's reply must not land")
	}
	if e.one("SELECT COALESCE(native_session_id,'') FROM runs WHERE id='new'") != "" {
		t.Fatal("the old session must not be written onto the new run")
	}
	if sid, _ := events[0]["session_id"].(*string); len(events) != 1 || events[0]["prior_run_id"] != "rc" || sid == nil || *sid != "s-old" {
		t.Fatal("hook_fenced carries the prior run and session", events)
	}
	e.send("c", "claude", `{"hook_event_name":"StopFailure","session_id":"s-old","prompt_id":"p-old","reason":"API Error: 500"}`)
	if e.status("newturn") != "in_flight" {
		t.Fatal("the previous run's StopFailure must not fail this run's turn")
	}
}

func TestALateHookFromThisSameRunStillFillsItsFallbackTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("t1", "rx", "cx", "web", "跑一次測試")
	e.sql("UPDATE runs SET native_session_id='s-live' WHERE id='rx'")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"s-live","turn-id":"turn-z","input-messages":["跑一次測試"],"last-assistant-message":"hook reply"}`)
	if e.status("t1") != "completed" || e.replies("t1") != "hook reply" {
		t.Fatal("a late hook from the same generation still fills", e.status("t1"), e.replies("t1"))
	}
}

func TestALateHookFromTheProcessBeforeAResumeCannotTouchTheResumedRunsTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var events []map[string]any
	e.p.Host = recHost{fakeHost: *e.host, events: &events}
	e.sql("UPDATE runs SET state='stopped', agent_status='unknown', native_session_id='s-same', ended_at=? WHERE id='rc'", e.ago(0))
	e.sql("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, native_session_id, started_at) VALUES ('new','c','running','working','pane-b','s-same',?)", e.ago(0))
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at)
VALUES ('newturn','cc','new','web','in_flight','ok','換身份之後問的',?)`, e.ago(0))
	fromRun := func(run, payload string) {
		b := body(t, "c", "claude", payload)
		b.RunID = strp(run)
		if err := e.p.Process(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	fromRun("rc", `{"hook_event_name":"StopFailure","session_id":"s-same","prompt_id":"p-a","reason":"You've hit your usage limit · resets 5pm"}`)
	if e.status("newturn") != "in_flight" {
		t.Fatal("the previous process's rate-limit must not close the resumed run's turn", e.status("newturn"))
	}
	if len(events) != 1 || events[0]["prior_run_id"] != "rc" {
		t.Fatal("fenced with the prior run", events)
	}
	fromRun("rc", `{"hook_event_name":"Stop","session_id":"s-same","prompt_id":"p-a","last_assistant_message":"身份 A 那一回合的半截回覆"}`)
	if e.one("SELECT native_turn_id FROM turns WHERE id='newturn'") != "" || e.status("newturn") != "in_flight" {
		t.Fatal("the previous process's Stop must not close the turn", e.status("newturn"))
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE conversation_id='cc' AND role='assistant'") != "0" {
		t.Fatal("the previous process's reply must not land, nor become an external turn")
	}
	fromRun("new", `{"hook_event_name":"StopFailure","session_id":"s-same","prompt_id":"p-b","reason":"You've hit your usage limit · resets 5pm"}`)
	if e.status("newturn") != "failed" {
		t.Fatal("the resumed run's own failure closes its turn", e.status("newturn"))
	}
}

func TestALateHookAnsweringAnotherPromptDoesNotFillTheFallbackTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("t1", "rx", "cx", "web", "跑一次測試")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"turn-z","input-messages":["順便看一下 lint"],"last-assistant-message":"hook reply"}`)
	if e.status("t1") != "completed_fallback" || e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='assistant'") != "0" {
		t.Fatal("another prompt's answer must not fill T1", e.status("t1"))
	}
	if got := e.one("SELECT group_concat(content, '|') FROM (SELECT m.content FROM turns t JOIN messages m ON m.turn_id=t.id WHERE t.conversation_id='cx' AND t.origin='external' ORDER BY m.role DESC, m.rowid)"); got != "順便看一下 lint|hook reply" {
		t.Fatal("the answer is recorded with its question on the external turn", got)
	}
}

func TestALateHookForTheFallbackTurnDoesNotCompleteTheNextInFlightTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("t1", "rx", "cx", "web", "第一句")
	e.turn("t2", "rx", "cx", "web", "第二句")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"turn-z","input-messages":["第一句"],"last-assistant-message":"第一件的回覆"}`)
	if e.status("t2") != "in_flight" || e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t2' AND role='assistant'") != "0" {
		t.Fatal("T1's reply must not close or fill T2", e.status("t2"))
	}
	if e.status("t1") != "completed" {
		t.Fatal("the reply completes its own turn", e.status("t1"))
	}
}

func TestALateHookAnsweringTheSamePromptStillFillsTheFallbackTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("t1", "rx", "cx", "web", "跑一次   測試")
	e.send("x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"turn-z","input-messages":["跑一次 測試"],"last-assistant-message":"hook reply"}`)
	if e.status("t1") != "completed" || e.replies("t1") != "hook reply" {
		t.Fatal(e.status("t1"), e.replies("t1"))
	}
}

func (e env) inboxRow(payload string) string {
	e.t.Helper()
	in := hookinbox.Inbox{DB: e.p.DB, Clock: e.p.Clock}
	b := body(e.t, "c", "claude", payload)
	if got, err := in.Accept(ctx, b, hookinbox.SourceHTTP); err != nil || got != hookinbox.Stored {
		e.t.Fatal("accept", got, err)
	}
	rows, err := in.Pending(ctx, e.ago(-time.Hour), 10)
	if err != nil || len(rows) != 1 {
		e.t.Fatal("pending", len(rows), err)
	}
	return rows[0].ID
}

func TestAnInboxRowReplayedAfterTheExternalTurnCommittedOpensNoSecondTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	payload := `{"hook_event_name":"Stop","last_assistant_message":"外部回合的回覆"}`
	row := e.inboxRow(payload)
	e.stopEvent("c", "claude", payload, row)
	if e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc'") != "1" || e.one("SELECT COUNT(*) FROM messages WHERE conversation_id='cc' AND source='hook'") != "1" {
		t.Fatal("the first delivery commits one turn and one hook message", e.log.all())
	}
	if e.one("SELECT source_event_id FROM turns WHERE conversation_id='cc'") != row {
		t.Fatal("the turn remembers which inbox event recorded it")
	}
	announced := e.count("message c assistant")
	e.stopEvent("c", "claude", payload, row)
	if e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc'") != "1" {
		t.Fatal("no second turn on replay")
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE conversation_id='cc' AND source='hook'") != "1" {
		t.Fatal("no second message on replay")
	}
	if e.count("message c assistant") <= announced {
		t.Fatal("the replay re-announces the committed message", e.log.all())
	}
}

func TestAnInboxRowReplayedAfterAnInFlightTurnWasCompletedOpensNoExternalTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rc", "cc", "web", "跑一次測試")
	payload := `{"hook_event_name":"Stop","last_assistant_message":"跑完了"}`
	row := e.inboxRow(payload)
	e.stopEvent("c", "claude", payload, row)
	if e.status("t1") != "completed" {
		t.Fatal(e.status("t1"))
	}
	turns := e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc'")
	hook := e.one("SELECT COUNT(*) FROM messages WHERE conversation_id='cc' AND source='hook'")
	e.stopEvent("c", "claude", payload, row)
	if e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc'") != turns {
		t.Fatal("the replay opens no external turn")
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE conversation_id='cc' AND source='hook'") != hook {
		t.Fatal("the replay adds no message")
	}
}

func (e env) notes(turn string) string {
	return e.one("SELECT COALESCE(group_concat(content, '|'), '') FROM messages WHERE turn_id=? AND role='system'", turn)
}

func (e env) failFirstInsert(role string) {
	e.t.Helper()
	e.sql(`CREATE TRIGGER flaky_insert BEFORE INSERT ON messages WHEN NEW.role='` + role + `' BEGIN SELECT RAISE(ABORT, 'disk hiccup'); END`)
}

func (e env) healInsert() {
	e.t.Helper()
	e.sql("DROP TRIGGER flaky_insert")
}

func TestAStopFailureClosesTheTurnAsFailedWithAReadableReason(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "跑一次測試")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","session_id":"s1","prompt_id":"p1","reason":"API Error: 429 rate_limit_error"}`)
	if e.status("t1") != "failed" || e.one("SELECT completed_at IS NOT NULL FROM turns WHERE id='t1'") != "1" || e.one("SELECT delivery FROM turns WHERE id='t1'") != "ok" {
		t.Fatal("turn", e.status("t1"), e.log.all())
	}
	if e.nativeIDs("t1") != "s1|p1" {
		t.Fatal("native ids", e.nativeIDs("t1"))
	}
	if n := e.notes("t1"); !strings.Contains(n, "額度或速率限制") || !strings.Contains(n, "429 rate_limit_error") || strings.Contains(n, "|") {
		t.Fatal("note", n)
	}
}

func TestClaudeMetaAPIBot402FailureGetsBillingNoteWithoutLoginOrLimit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE bots SET kind='muse-claude', model='muse-ember-1.1-api' WHERE id='c'")
	e.turn("t1", "rc", "cc", "web", "跑一次測試")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","session_id":"s1","prompt_id":"p1","reason":"API Error: 402 Payment Required"}`)
	if e.status("t1") != "failed" {
		t.Fatal("turn", e.status("t1"), e.log.all())
	}
	if n := e.notes("t1"); !strings.Contains(n, "Meta API 帳單或金鑰有問題") {
		t.Fatal("note must carry the billing message", n)
	}
	if e.log.has("auth c") || e.log.has("limit c") {
		t.Fatalf("meta bot must not flag login or the plan limit: %v", e.log.all())
	}
}

func TestClaudePlanBotAuthFailureStillFlagsLogin(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "跑一次測試")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","session_id":"s1","prompt_id":"p1","reason":"OAuth token expired; please login"}`)
	if e.status("t1") != "failed" || !e.log.has("auth c") {
		t.Fatal("plan bot auth failure must flag login", e.status("t1"), e.log.all())
	}
	if n := e.notes("t1"); strings.Contains(n, "Meta API 帳單或金鑰有問題") {
		t.Fatal("plan bot note must not carry the billing message", n)
	}
}

func TestAUserInterruptIsNeverRecordedAsAProviderFailure(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "跑一次測試")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","session_id":"sa","prompt_id":"pa","reason":"[Request interrupted by user]"}`)
	if e.status("t1") != "in_flight" || e.notes("t1") != "" {
		t.Fatal("user interrupt", e.status("t1"), e.notes("t1"))
	}
	e.turn("t2", "ro", "co", "web", "跑一次測試")
	e.ints.echo = true
	e.send("o", "claude", `{"hook_event_name":"StopFailure","session_id":"sb","prompt_id":"pb"}`)
	if e.status("t2") != "in_flight" || e.notes("t2") != "" {
		t.Fatal("echo of a just-sent Esc", e.status("t2"), e.notes("t2"))
	}
}

func TestALateOrReplayedStopFailureDoesNotCloseATurnTwice(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "跑一次測試")
	e.sql("UPDATE turns SET status='completed', completed_at=? WHERE id='t1'", e.ago(0))
	failure := `{"hook_event_name":"StopFailure","session_id":"s9","prompt_id":"p9","error":"server_error"}`
	e.send("c", "claude", failure)
	if e.status("t1") != "completed" || e.notes("t1") != "" {
		t.Fatal("closed turn reopened or noted", e.status("t1"), e.notes("t1"))
	}
	e.send("c", "claude", failure)
	if e.status("t1") != "completed" || e.notes("t1") != "" {
		t.Fatal("replay changed the turn", e.status("t1"), e.notes("t1"))
	}
}

func TestAnotherBotsHookCannotPreClaimMySessionAndTurnIDs(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("ta", "ro", "co", "web", "x")
	e.turn("tv", "rc", "cc", "web", "x")
	stop := func(bot, msg string) string {
		return `{"hook_event_name":"Stop","session_id":"s-shared","prompt_id":"p-shared","last_assistant_message":"` + msg + `"}`
	}
	e.send("o", "claude", stop("u", "我先到"))
	if e.status("ta") != "completed" {
		t.Fatal("attacker", e.status("ta"))
	}
	e.send("c", "claude", stop("u", "我才是被問的那顆"))
	if e.status("tv") != "completed" {
		t.Fatal("another bot's id must not make the victim's completion a duplicate", e.status("tv"))
	}
	e.turn("ta2", "ro", "co", "web", "x")
	e.turn("tv2", "rc", "cc", "web", "x")
	fail := `{"hook_event_name":"StopFailure","session_id":"s-f","prompt_id":"p-f","error":"server_error"}`
	e.send("o", "claude", fail)
	e.send("c", "claude", fail)
	if e.status("tv2") != "failed" {
		t.Fatal("victim after pre-claim", e.status("tv2"))
	}
}

func TestAnExternalTurnSurvivesNativeIDsAnotherBotAlreadyUsed(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("ta", "ro", "co", "web", "x")
	e.turn("tv", "rc", "cc", "web", "x")
	e.sql("UPDATE turns SET status='completed', completed_at=? WHERE id='tv'", e.ago(0))
	stop := `{"hook_event_name":"Stop","session_id":"s-ext","prompt_id":"p-ext","last_assistant_message":"終端那句的回答"}`
	e.send("o", "claude", stop)
	if e.status("ta") != "completed" {
		t.Fatal("attacker", e.status("ta"))
	}
	e.send("c", "claude", stop)
	if n := e.one("SELECT COUNT(*) FROM messages WHERE conversation_id='cc' AND role='assistant' AND content='終端那句的回答'"); n != "1" {
		t.Fatal("the victim's external turn and reply must be recorded", n)
	}
}

func TestPayloadsOfTheWrongShapeAreHandledWithoutPanicking(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "跑一次測試")
	for _, payload := range []string{
		`"a string"`,
		`5`,
		`[1,2,3]`,
		`null`,
		`{"hook_event_name":5}`,
		`{"hook_event_name":"UserPromptSubmit","prompt":12}`,
	} {
		e.send("c", "claude", payload)
	}
	var deep any = "x"
	for i := 0; i < 200; i++ {
		deep = map[string]any{"a": deep}
	}
	if err := e.p.Process(ctx, hookrecv.HookBody{BotID: "c", Provider: "claude", Payload: map[string]any{"hook_event_name": "PostToolUse", "tool_use_id": nil, "tool_response": deep}}); err != nil {
		t.Fatal(err)
	}
	if e.status("t1") != "in_flight" {
		t.Fatal("wrong-shape payloads closed the turn", e.status("t1"))
	}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":7,"prompt_id":["x"],"last_assistant_message":{"not":"text"}}`)
	if e.status("t1") != "completed" {
		t.Fatal("weird stop", e.status("t1"))
	}
}

func TestAReplyWhoseFirstAttemptFailedHalfwaySurvivesTheRetry(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "跑一次測試")
	stop := body(t, "c", "claude", `{"hook_event_name":"Stop","session_id":"s-r","prompt_id":"p-r","last_assistant_message":"測試全綠"}`)
	e.failFirstInsert("assistant")
	if err := e.p.Process(ctx, stop); err == nil {
		t.Fatal("a failed reply insert must surface so the inbox retries")
	}
	e.healInsert()
	if err := e.p.Process(ctx, stop); err != nil {
		t.Fatal(err)
	}
	if e.status("t1") != "completed" || e.replies("t1") != "測試全綠" {
		t.Fatal("the retry must not lose the reply to dedup", e.status("t1"), e.replies("t1"))
	}
}

func TestAnExternalReplyWhoseFirstAttemptFailedHalfwaySurvivesTheRetry(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "跑一次測試")
	e.sql("UPDATE turns SET status='completed', completed_at=? WHERE id='t1'", e.ago(0))
	stop := body(t, "c", "claude", `{"hook_event_name":"Stop","session_id":"s-x","prompt_id":"p-x","last_assistant_message":"終端手打那句的回答"}`)
	e.failFirstInsert("assistant")
	if err := e.p.Process(ctx, stop); err == nil {
		t.Fatal("a failed reply insert must surface so the inbox retries")
	}
	e.healInsert()
	if err := e.p.Process(ctx, stop); err != nil {
		t.Fatal(err)
	}
	if n := e.one("SELECT COUNT(*) FROM messages WHERE conversation_id='cc' AND role='assistant' AND content='終端手打那句的回答'"); n != "1" {
		t.Fatal("exactly one external reply after the retry", n)
	}
}

func TestAStopFailureNoteWhoseFirstAttemptFailedHalfwaySurvivesTheRetry(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "跑一次測試")
	failure := body(t, "c", "claude", `{"hook_event_name":"StopFailure","session_id":"s-f","prompt_id":"p-f","error":"server_error","reason":"API Error: 500"}`)
	e.failFirstInsert("system")
	if err := e.p.Process(ctx, failure); err == nil {
		t.Fatal("a failed note insert must surface so the inbox retries")
	}
	e.healInsert()
	if err := e.p.Process(ctx, failure); err != nil {
		t.Fatal(err)
	}
	if e.status("t1") != "failed" || e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='system'") != "1" || !strings.Contains(e.notes("t1"), "API Error: 500") {
		t.Fatal("the failed turn must keep its reason", e.status("t1"), e.notes("t1"))
	}
}

func TestALateFillWhoseFirstAttemptFailedHalfwaySurvivesTheRetry(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rx", "cx", "web", "跑一次 測試")
	done := body(t, "x", "codex", `{"type":"agent-turn-complete","thread-id":"thread-x","turn-id":"turn-1","input-messages":["跑一次 測試"],"last-assistant-message":"hook reply"}`)
	e.failFirstInsert("assistant")
	if err := e.p.Process(ctx, done); err == nil {
		t.Fatal("a failed late fill must surface so the inbox retries")
	}
	e.healInsert()
	if err := e.p.Process(ctx, done); err != nil {
		t.Fatal(err)
	}
	if e.status("f") != "completed" || e.replies("f") != "hook reply" {
		t.Fatal("the retry must not lose the late reply", e.status("f"), e.replies("f"))
	}
}

func TestAQuotaStopFailureRecordsTheLimitBeforeTheTurnEnds(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","session_id":"s1","prompt_id":"p1","error":"server_error","last_assistant_message":"API Error: 529 overloaded_error"}`)
	if e.status("t1") != "failed" || e.log.has("limit c") {
		t.Fatal("an overload is not an exhausted quota", e.status("t1"), e.log.all())
	}
	e.turn("t2", "rc", "cc", "web", "y")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","session_id":"s2","prompt_id":"p2","error":"rate_limit","last_assistant_message":"You've hit your session limit · resets 5pm"}`)
	if e.status("t2") != "failed" || e.count("limit c") != 1 {
		t.Fatal(e.status("t2"), e.log.all())
	}
	limit, end := -1, -1
	for i, c := range e.log.all() {
		switch c {
		case "limit c":
			limit = i
		case "after_turn_end rc t2":
			end = i
		}
	}
	if limit < 0 || end < 0 || limit > end {
		t.Fatal("the limit must be recorded before the turn ends", e.log.all())
	}
}

func TestAQuotaStopFailureWhoseHostCannotBeReadFailsAndHoldsTheQueue(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	ev := body(t, "c", "claude", `{"hook_event_name":"StopFailure","session_id":"s-far","prompt_id":"p1","error":"rate_limit","last_assistant_message":"You've hit your session limit · resets 5pm"}`)
	e.sql("ALTER TABLE bots RENAME TO bots_unreadable")
	if err := e.p.Process(ctx, ev); err == nil {
		t.Fatal("an unreadable bot must fail this event so the inbox retries it")
	}
	e.sql("ALTER TABLE bots_unreadable RENAME TO bots")
	if e.status("t1") != "in_flight" {
		t.Fatal(e.status("t1"), e.log.all())
	}
	e.sql("ALTER TABLE projects RENAME TO projects_unreadable")
	e.host.unreadable = true
	if err := e.p.Process(ctx, ev); err == nil {
		t.Fatal("an unreadable host must fail this event, not count as no limit")
	}
	if !slices.Equal(e.log.all(), []string{"owe c"}) || e.status("t1") != "in_flight" {
		t.Fatal("the host owes the limit and writes no cell; the turn stays open", e.status("t1"), e.log.all())
	}
	e.host.unreadable = false
	e.sql("ALTER TABLE projects_unreadable RENAME TO projects")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","session_id":"s-far","prompt_id":"p1","error":"rate_limit","last_assistant_message":"You've hit your session limit · resets 5pm"}`)
	if e.count("limit c") != 1 || e.status("t1") != "failed" {
		t.Fatal("the retry records the limit and closes the turn", e.status("t1"), e.log.all())
	}
}

func TestAStatusLineWhoseHostCannotBeReadIsDroppedNotWrittenToTheLocalKey(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	line := body(t, "c", "claude", `{"hook_event_name":"StatusLine","rate_limits":{"five_hour":{"used_percentage":3.0,"resets_at":4102444800}}}`)
	e.sql("ALTER TABLE projects RENAME TO projects_unreadable")
	if err := e.p.Process(ctx, line); err == nil {
		t.Fatal("an unreadable host must drop the reading and fail, not write it to the local key")
	}
	e.sql("ALTER TABLE projects_unreadable RENAME TO projects")
	if e.count("quota claude") != 0 {
		t.Fatal(e.log.all())
	}
	if err := e.p.Process(ctx, line); err != nil {
		t.Fatal(err)
	}
	if e.count("quota claude") != 1 {
		t.Fatal("a readable host takes the reading on the next redraw", e.log.all())
	}
}

func TestAQuotaStopFailureAfterAnEscStillRecordsTheLimit(t *testing.T) {
	t.Parallel()
	const limit = `"hook_event_name":"StopFailure","error":"rate_limit","last_assistant_message":"You've hit your session limit · resets 5pm"`
	e := setup(t)
	e.turn("ta", "rc", "cc", "web", "x")
	e.sql("UPDATE turns SET status='failed', completed_at='2026-09-16T00:00:02.000Z' WHERE id='ta'")
	e.sql("UPDATE runs SET agent_status='idle' WHERE id='rc'")
	e.send("c", "claude", `{`+limit+`,"session_id":"sa","prompt_id":"p-late"}`)
	if e.count("limit c") != 1 || e.status("ta") != "failed" {
		t.Fatal("with no turn to hang it on the limit is still recorded", e.status("ta"), e.log.all())
	}

	e.turn("tb", "ro", "co", "web", "y")
	e.ints.echo = true
	e.send("o", "claude", `{`+limit+`,"session_id":"sb","prompt_id":"p-b"}`)
	e.ints.echo = false
	if e.status("tb") != "in_flight" || e.count("limit o") != 1 {
		t.Fatal("an echo of the interrupt records the limit and leaves the turn alone", e.status("tb"), e.log.all())
	}

	e.sql("UPDATE runs SET state='stopped' WHERE id='ro'")
	e.send("o", "claude", `{`+limit+`,"session_id":"sc","prompt_id":"p-c"}`)
	if e.count("limit o") != 1 {
		t.Fatal("without a run the limit is not recorded on the current identity", e.log.all())
	}

	e.turn("td", "rc", "cc", "web", "z")
	ev := `{` + limit + `,"session_id":"sd","prompt_id":"p-d"}`
	e.send("c", "claude", ev)
	if e.status("td") != "failed" || e.count("limit c") != 2 {
		t.Fatal("the first delivery records it", e.status("td"), e.log.all())
	}
	e.send("c", "claude", ev)
	if e.count("limit c") != 2 {
		t.Fatal("a replay does not record it again", e.log.all())
	}
}

func TestSubagentEventsUpdateTheRunsSnapshotWithoutTouchingAnyTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	snapshot := func() map[string]any {
		var m map[string]any
		if err := json.Unmarshal([]byte(e.one("SELECT COALESCE(subagent_json,'') FROM runs WHERE id='rc'")), &m); err != nil {
			t.Fatal("snapshot written", err)
		}
		return m
	}
	e.send("c", "claude", `{"hook_event_name":"SubagentStart","agent_id":"a1","agent_type":"Explore"}`)
	if s := snapshot(); s["event"] != "start" || s["agent_id"] != "a1" || s["agent_type"] != "Explore" || s["transcript_path"] != nil {
		t.Fatal("start", s)
	}
	messages := e.one("SELECT COUNT(*) FROM messages")
	e.send("c", "claude", `{"hook_event_name":"SubagentStop","agent_id":"a1","agent_type":"Explore","agent_transcript_path":"/tmp/a1.jsonl","stop_hook_active":false,"last_assistant_message":"SubagentHandback report: found 3 files"}`)
	if s := snapshot(); s["event"] != "stop" || s["transcript_path"] != "/tmp/a1.jsonl" {
		t.Fatal("the later stop replaces the start", s)
	}
	if e.one("SELECT COUNT(*) FROM messages") != messages {
		t.Fatal("a subagent's handback report must not become a reply of the parent turn")
	}
	if e.status("t1") != "in_flight" {
		t.Fatal("subagent events must not touch a turn", e.status("t1"))
	}
}

func TestPreCompactMarksTheRunUntilTheCompactionSessionOrTheTurnEnds(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	marked := func() bool { return e.p.Compacting.JSONAt("rc", e.p.Clock.Now()) != nil }
	e.send("c", "claude", `{"hook_event_name":"PreCompact","agent_id":"sub-1","agent_type":"general-purpose"}`)
	if marked() {
		t.Fatal("a subagent's PreCompact does not mark the parent bot")
	}
	e.send("c", "claude", `{"hook_event_name":"PreCompact","trigger":"manual"}`)
	if !marked() || e.status("t1") != "in_flight" {
		t.Fatal("the main session's PreCompact marks the run and touches no turn", e.status("t1"))
	}
	e.send("c", "claude", `{"hook_event_name":"SessionStart","source":"compact","session_id":"s-sub","agent_id":"sub-1","agent_type":"general-purpose"}`)
	if !marked() {
		t.Fatal("a subagent's SessionStart does not clear the parent's mark")
	}
	if e.one("SELECT COALESCE(native_session_id,'') FROM runs WHERE id='rc'") == "s-sub" {
		t.Fatal("a subagent's SessionStart must not overwrite the parent's native session id")
	}
	e.send("c", "claude", `{"hook_event_name":"PostCompact"}`)
	if marked() {
		t.Fatal("the main session's PostCompact clears the mark")
	}
	e.send("c", "claude", `{"hook_event_name":"PreCompact","trigger":"auto"}`)
	e.send("c", "claude", `{"hook_event_name":"SessionStart","source":"compact","session_id":"s-cmp"}`)
	if marked() {
		t.Fatal("the SessionStart that ends a compaction clears the mark")
	}
	e.send("c", "claude", `{"hook_event_name":"PreCompact","trigger":"auto"}`)
	if !marked() {
		t.Fatal("marked again before the failure")
	}
	e.send("c", "claude", `{"hook_event_name":"StopFailure","session_id":"s-cmp","prompt_id":"p1","error":"rate_limit"}`)
	if marked() {
		t.Fatal("a failed turn clears the mark too")
	}
}

func TestMainToolActivityAfterPreCompactClearsTheMarkOnceTheGraceHasPassed(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	marked := func() bool { return e.p.Compacting.JSONAt("rc", e.p.Clock.Now()) != nil }
	e.send("c", "claude", `{"hook_event_name":"PreCompact","trigger":"auto"}`)
	e.send("c", "claude", `{"hook_event_name":"PostToolUse","tool_name":"Bash"}`)
	if !marked() {
		t.Fatal("main tool events inside the grace do not clear the mark")
	}
	e.send("c", "claude", `{"hook_event_name":"PostToolUse","tool_name":"Bash","agent_id":"sub-1","agent_type":"general-purpose"}`)
	e.p.Compacting.End("rc")
	e.p.Compacting.Begin("rc", e.p.Clock.Now().Add(-time.Duration(compacting.HookGraceSecs+1)*time.Second))
	e.send("c", "claude", `{"hook_event_name":"PostToolUse","tool_name":"Bash","agent_id":"sub-1","agent_type":"general-purpose"}`)
	if !marked() {
		t.Fatal("a subagent's tool event does not clear the parent's mark")
	}
	e.send("c", "claude", `{"hook_event_name":"PostToolUse","tool_name":"Bash"}`)
	if marked() || e.status("t1") != "in_flight" {
		t.Fatal("after the grace the main tool event clears the mark and touches no turn", e.status("t1"))
	}
}

func TestASubagentEventWithNoActiveRunIsAQuietNoOp(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE runs SET state='exited' WHERE id='ro'")
	e.send("o", "claude", `{"hook_event_name":"SubagentStart","agent_id":"a1"}`)
	if n := e.one("SELECT COUNT(*) FROM runs WHERE bot_id='o'"); n != "1" {
		t.Fatal("no run, nothing is invented", n)
	}
}

func TestPostToolUseClassifiesAHerdrSpawnAsAHint(t *testing.T) {
	t.Parallel()
	spawn := hookrecv.Classify("claude", payloadOf(t, `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"herdr agent start kid --kind claude --pane w1:p2"},"tool_response":{"stdout":"{\"id\":\"cli:agent:start\",\"result\":{\"agent\":{\"pane_id\":\"w1:p2\"}}}","stderr":""}}`))
	if spawn.Type != hookrecv.SpawnHint || !slices.Equal(spawn.PaneIDs, []string{"w1:p2"}) {
		t.Fatal("a herdr spawn is a hint", spawn)
	}
	ls := hookrecv.Classify("claude", payloadOf(t, `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"ls -la"},"tool_response":{"stdout":"total 0\n","stderr":""}}`))
	if ls.Type != hookrecv.Ignore {
		t.Fatal("an ordinary command output is ignored", ls)
	}
}

func TestASpawnHintIsRecordedAgainstTheBotThatSentIt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("c", "claude", `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"herdr agent start kid --kind claude --pane w1:p2"},"tool_response":{"stdout":"{\"id\":\"cli:agent:start\",\"result\":{\"agent\":{\"pane_id\":\"w1:p2\"}}}","stderr":""}}`)
	if got := e.one("SELECT bot_id FROM spawn_hints WHERE pane_id='w1:p2'"); got != "c" {
		t.Fatal("the hint belongs to the bot that sent it", got)
	}
}

func TestASpoolSpawnClaimIsRecordedAgainstTheBotThatWroteIt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	if hookrecv.Classify("claude", payloadOf(t, `{"hook_event_name":"AmSpawnClaim"}`)).Type != hookrecv.Ignore {
		t.Fatal("a claim without a pane_id is dropped")
	}
	e.send("c", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:p7","parent_run_id":"rc"}`)
	if got := e.one("SELECT bot_id FROM spawn_claims WHERE pane_id='w1:p7'"); got != "c" {
		t.Fatal("the pane is the one the bot opened", got)
	}
}

func TestASpoolSpawnClaimForAPaneHeldByAnotherLiveBotIsRefused(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("c", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:held","parent_run_id":"rc"}`)
	e.send("o", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:held"}`)
	if got := e.one("SELECT bot_id FROM spawn_claims WHERE pane_id='w1:held'"); got != "c" {
		t.Fatal("another live bot took the held pane", got)
	}
}

func TestASpoolSpawnClaimAfterAdoptionOfTheClaimantsChildIsRecorded(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, parent_bot_id) VALUES ('kz','p','kid','claude','h7','t','child','c')")
	e.sql("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('rkz','kz','running','idle','w1:kid','2026-09-16T00:00:03.000Z')")
	e.send("c", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:kid","parent_run_id":"rc"}`)
	if got := e.one("SELECT bot_id FROM spawn_claims WHERE pane_id='w1:kid'"); got != "c" {
		t.Fatal("a parent could not claim its adopted child's pane", got)
	}
}

func TestASpoolSpawnClaimOverAStalePaneTakesItOverAndAFreshOneIsKept(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("o", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:stale"}`)
	e.sql("UPDATE spawn_claims SET created_at='2000-01-01T00:00:00.000Z' WHERE pane_id='w1:stale'")
	e.send("c", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:stale"}`)
	if got := e.one("SELECT bot_id FROM spawn_claims WHERE pane_id='w1:stale'"); got != "c" {
		t.Fatal("a stale claim with no run was not taken over", got)
	}
	e.send("o", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:fresh"}`)
	e.send("c", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:fresh"}`)
	if got := e.one("SELECT bot_id FROM spawn_claims WHERE pane_id='w1:fresh'"); got != "o" {
		t.Fatal("a fresh claim of another live bot was taken over", got)
	}
}

func payloadOf(t *testing.T, raw string) any {
	return body(t, "c", "claude", raw).Payload
}

func TestRelayAnnounceStaysWithItsStableRunAndDoesNotFollowAReusedName(t *testing.T) {
	t.Parallel()
	e := setup(t)
	const text = "延遲報備只歸穩定 run，舊名字被重用也不能改變收件者"
	announce := `{"hook_event_name":"AmRelayAnnounce","to_bot_id":"c","to_run_id":"rc","delivery_id":"nr-stable-delivery","text":"` + text + `"}`
	e.send("o", "claude", announce)
	if _, ok := e.p.Relays.ClaimRelayed("local", "ro", text); ok {
		t.Fatal("the other run never receives it")
	}
	if got, ok := e.p.Relays.ClaimRelayed("local", "rc", text); !ok || got.FromBot != "o" {
		t.Fatal("the stable target run receives it from its sender", got, ok)
	}
	e.send("o", "claude", announce)
	if _, ok := e.p.Relays.ClaimRelayed("local", "rc", text); ok {
		t.Fatal("a replay of the same delivery cannot claim again")
	}
}

func TestSpooledSpawnClaimsSurviveTheParentSleepingAndARename(t *testing.T) {
	t.Parallel()
	e := setup(t)
	claimed := func(pane string) string { return e.one("SELECT bot_id FROM spawn_claims WHERE pane_id='" + pane + "'") }
	e.sql("UPDATE runs SET state='stopped' WHERE id='rc'")
	e.send("c", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:p7","parent_run_id":"rc"}`)
	if claimed("w1:p7") != "c" {
		t.Fatal("the claim is recorded against the bot that wrote it")
	}
	e.sql("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('rc2','c','running','idle','2026-09-16T00:00:03.000Z')")
	e.sql("UPDATE bots SET name='renamed' WHERE id='c'")
	e.sql("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('n','p','c','claude','h9','9')")
	if claimed("w1:p7") != "c" {
		t.Fatal("a rename or a reused name does not move the claim")
	}
	delayed := body(t, "c", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:p-replayed","parent_run_id":"rc"}`)
	rc := "rc"
	delayed.RunID = &rc
	if err := e.p.Process(ctx, delayed); err != nil {
		t.Fatal(err)
	}
	if claimed("w1:p-replayed") != "c" {
		t.Fatal("a delayed claim from the old run is still recorded")
	}
	e.send("c", "claude", `{"hook_event_name":"AmSpawnClaim","pane_id":"w1:p8"}`)
	if claimed("w1:p8") != "c" {
		t.Fatal("a claim without a parent run is recorded too")
	}
}

func TestALateRelayAnnounceAttributesTheEchoAlreadyStored(t *testing.T) {
	t.Parallel()
	e := setup(t)
	const text = "我是 robins-hub-bf3xq3。console PR #95 的 test／lint 卡在排隊"
	e.turn("tx", "rc", "cc", "external", "x")
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('echo','cc','tx','user',?,'hook','2026-12-09T10:00:00.000Z')", text)
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('web','cc',NULL,'user',?,'web','2026-12-09T10:00:01.000Z')", text)
	e.send("o", "claude", `{"hook_event_name":"AmRelayAnnounce","to_bot_id":"c","to_run_id":"rc","delivery_id":"delivery-robins-hub","text":"`+text+`"}`)
	if got := e.one("SELECT COALESCE(relay_from,'') FROM messages WHERE id='echo'"); got != "o" {
		t.Fatal("the stored echo is attributed to the sender", got)
	}
	if got := e.one("SELECT COALESCE(relay_from,'') FROM messages WHERE id='web'"); got != "" {
		t.Fatal("an identical web message is untouched", got)
	}
	if _, ok := e.p.Relays.ClaimRelayed("local", "rc", text); ok {
		t.Fatal("the announce is used up by the backfill; it is not claimed again")
	}
}

func TestALateHookReplacesTheFallbackReplyWrittenLastWhenTwoShareAMillisecond(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("t-late", "rc", "cc", "web", "x")
	e.say("m-zzz-first", "cc", "t-late", "assistant", "備援一", "terminal_fallback")
	e.say("m-aaa-second", "cc", "t-late", "assistant", "備援二", "terminal_fallback")
	e.sql("UPDATE messages SET created_at='2026-10-01T00:00:01.000Z' WHERE turn_id='t-late'")
	if err := e.fill(e.turnRow("t-late"), "hook 原文", nil, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if got := e.replies("t-late"); got != "備援一|hook 原文" {
		t.Fatal("the reply written last is the one the hook replaces", got)
	}
}

func TestATurnOpenedInTheSameMillisecondAfterThisOneCountsAsInBetween(t *testing.T) {
	t.Parallel()
	e := setup(t)
	for _, id := range []string{"t-zzz-first", "t-aaa-second"} {
		e.sql("INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES (?,'cc','web','in_flight','ok','2026-10-01T00:00:00.000Z')", id)
	}
	fired := "2026-10-01T00:00:05Z"
	first, second := e.turnRow("t-zzz-first"), e.turnRow("t-aaa-second")
	if within, err := e.p.firedWithin(ctx, first, &fired); err != nil || within {
		t.Fatal("the same-millisecond turn written later opened after it", within, err)
	}
	if within, err := e.p.firedWithin(ctx, second, &fired); err != nil || !within {
		t.Fatal("nothing opened after the last turn", within, err)
	}
}

func TestARelayAnnounceIsNotClaimedByASameNamedAgentOnAnotherHost(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO projects (id, path, label, host, created_at) VALUES ('pr','/r','remote','mac2','t')")
	e.sql("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('r','pr','c','claude','h9','9')")
	e.sql("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('rr','r','running','idle','2026-09-16T00:00:00.000Z')")
	const text = "請幫我看一下這個同名 agent 的跨主機報備是不是會被認錯"
	e.send("o", "claude", `{"hook_event_name":"AmRelayAnnounce","to_bot_id":"c","to_run_id":"rc","delivery_id":"delivery-proj-same-name-host","text":"`+text+`"}`)
	if _, ok := e.p.Relays.ClaimRelayed("mac2", "rr", text); ok {
		t.Fatal("another host's same-named agent cannot claim it")
	}
	if got, ok := e.p.Relays.ClaimRelayed("local", "rc", text); !ok || got.FromBot != "o" {
		t.Fatal("the real recipient claims it as before", got, ok)
	}
}

func TestARelayAnnounceCarriesTheSenderTurnIntoTheEchoItAttributes(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('st','co','web','in_flight','ok','2026-09-16T00:00:01.000Z')")
	const text = "請核准這一則，寄件的時候我還在跑這一回合"
	e.send("o", "claude", `{"hook_event_name":"AmRelayAnnounce","to_bot_id":"c","to_run_id":"rc","delivery_id":"delivery-proj-relay-turn","text":"`+text+`"}`)
	got, ok := e.p.Relays.ClaimRelayed("local", "rc", text)
	if !ok || got.FromBot != "o" || got.FromTurn == nil || *got.FromTurn != "st" {
		t.Fatal("the echo carries the sender's running turn", got, ok)
	}
}

func TestALateRelayAnnounceAttributesATerminalFallbackEcho(t *testing.T) {
	t.Parallel()
	e := setup(t)
	const text = "請幫我檢查 PR #95，終端截取的 prompt echo"
	e.turn("tx", "rc", "cc", "external", "x")
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('echo','cc','tx','user',?,'terminal_fallback','2026-12-09T10:00:00.000Z')", text)
	e.send("o", "claude", `{"hook_event_name":"AmRelayAnnounce","to_bot_id":"c","to_run_id":"rc","delivery_id":"delivery-robins-hub-terminal-734","text":"`+text+`"}`)
	if got := e.one("SELECT COALESCE(relay_from,'') FROM messages WHERE id='echo'"); got != "o" {
		t.Fatal("a terminal_fallback echo is still backfilled by a late announce", got)
	}
}

func TestALateRelayAnnounceDoesNotAttributeAMatchingWebPrefix(t *testing.T) {
	t.Parallel()
	e := setup(t)
	const text = "請幫我檢查 PR #95，先跑 test 再回報，附上失敗摘要"
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('web','cc',NULL,'user','請幫我檢查 PR #95，先跑 test','web','2026-12-09T10:00:01.000Z')")
	e.send("o", "claude", `{"hook_event_name":"AmRelayAnnounce","to_bot_id":"c","to_run_id":"rc","delivery_id":"delivery-robins-hub-prefix-734","text":"`+text+`"}`)
	if got := e.one("SELECT COALESCE(relay_from,'') FROM messages WHERE id='web'"); got != "" {
		t.Fatal("a matching 12+ character prefix does not turn a web message into a relay", got)
	}
}

func TestAnExternalTurnDoesNotRestoreThePromptThatWasAlreadyAnswered(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('answered','cc','rc','web','completed','ok','2026-09-16T00:00:02.000Z','2026-09-16T00:00:03.000Z')")
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('um','cc','answered','user','ui 審查你自己做','web','2026-09-16T00:00:02.000Z')")
	repeats := func(text string) bool {
		var ok bool
		if err := e.p.read(func(q db.CoreConn) (err error) {
			ok, err = repeatsAnsweredPrompt(ctx, q, "cc", "external", text)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !repeats("ui 審查你自己做") {
		t.Fatal("the same sentence whose turn is closed is the old one")
	}
	if repeats("另一句新的話") {
		t.Fatal("a new sentence is stored")
	}
}

func TestAResentPromptIsStoredButABackgroundWakeUpIsNot(t *testing.T) {
	t.Parallel()
	ts := func(d time.Duration) string {
		return time.Now().Add(d).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	answeredAt := ts(-2 * time.Hour)
	stop := func(e env, extra string) {
		e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-x","prompt_id":"p-x","transcript_path":"/Users/me/.claude/projects/x/s.jsonl","last_assistant_message":"背景工作做完了","agm_user_text":"現在部 demo"`+extra+`}`)
	}
	cases := []struct {
		name   string
		extra  string
		stored bool
	}{
		{"typed after the answer", `,"agm_origin_kind":"human","agm_origin_at":"` + ts(0) + `"`, true},
		{"typed long before the answer", `,"agm_origin_kind":"human","agm_origin_at":"` + ts(-4*time.Hour) + `"`, false},
		{"origin time missing", `,"agm_origin_kind":"human"`, false},
		{"task notification", `,"agm_origin_kind":"task-notification","agm_origin_at":"` + ts(0) + `"`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('answered','cc','rc','web','completed','ok',?,?)", answeredAt, answeredAt)
			e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('um','cc','answered','user','現在部 demo','web',?)", answeredAt)
			e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('ext','cc','rc','external','in_flight','ok',?)", ts(-time.Minute))
			stop(e, c.extra)
			users := e.users("ext")
			if c.stored && users != "現在部 demo" || !c.stored && users != "" {
				t.Fatal("stored user text", users)
			}
			if e.status("ext") != "completed" {
				t.Fatal("the external turn closes either way", e.status("ext"))
			}
		})
	}
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('answered','cc','rc','web','completed','ok',?,?)", answeredAt, answeredAt)
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('um','cc','answered','user','現在部 demo','web',?)", answeredAt)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('ext','cc','rc','external','in_flight','ok',?)", ts(-time.Minute))
	stop(e, "")
	if e.users("ext") != "" {
		t.Fatal("a hook.sh without an origin stores nothing", e.users("ext"))
	}
}

const coreStoreConnsInTests = 1

func coreStoreConnsHeld(t *testing.T, e env) (int, func()) {
	t.Helper()
	release := make(chan struct{})
	n := 0
	for {
		started := make(chan struct{})
		go func() {
			_ = e.p.DB.Read(func(q db.CoreConn) error {
				rows, err := q.QueryContext(ctx, "SELECT 1")
				if err != nil {
					return err
				}
				defer rows.Close()
				close(started)
				<-release
				return rows.Err()
			})
		}()
		select {
		case <-started:
			n++
		case <-time.After(time.Second):
			return n, func() { close(release) }
		}
	}
}

func TestStopNeedsOnlyOneFreeConnection(t *testing.T) {
	t.Parallel()
	ts := func(d time.Duration) string {
		return time.Now().Add(d).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	answeredAt := ts(-2 * time.Hour)
	for _, fallbackClosed := range []bool{false, true} {
		e := setup(t)
		size, releaseMeasure := coreStoreConnsHeld(t, e)
		releaseMeasure()
		if size != coreStoreConnsInTests {
			t.Fatalf("the core store has %d connections, not %d: hold size-1 of them here and re-check what this test proves before changing coreStoreConnsInTests", size, coreStoreConnsInTests)
		}
		release := make(chan struct{})
		for range size - 1 {
			started := make(chan struct{})
			go func() {
				_ = e.p.DB.Read(func(q db.CoreConn) error {
					rows, err := q.QueryContext(ctx, "SELECT 1")
					if err != nil {
						return err
					}
					defer rows.Close()
					close(started)
					<-release
					return rows.Err()
				})
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("could not hold the read connections")
			}
		}
		defer close(release)
		e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('answered','cc','rc','web','completed','ok',?,?)", answeredAt, answeredAt)
		e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('um','cc','answered','user','現在部 demo','web',?)", answeredAt)
		status := "in_flight"
		if fallbackClosed {
			status = "completed_fallback"
		}
		e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('ext','cc','rc','external',?,'ok',?,?)", status, ts(-time.Minute), ts(-30*time.Second))
		if fallbackClosed {
			e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('fb','cc','ext','assistant','⏺ 畫面備援','terminal_fallback',?)", ts(-30*time.Second))
		}
		hook := body(t, "c", "claude", `{"hook_event_name":"Stop","session_id":"s-x","prompt_id":"p-x","transcript_path":"/Users/me/.claude/projects/x/s.jsonl","last_assistant_message":"背景工作做完了","agm_user_text":"現在部 demo","agm_origin_kind":"human","agm_origin_at":"`+ts(0)+`"}`)
		done := make(chan error, 1)
		go func() { done <- e.p.Process(ctx, hook) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the hook must not take a second connection while it holds one", fallbackClosed)
		}
		if e.users("ext") != "現在部 demo" || e.status("ext") != "completed" {
			t.Fatal("the resent prompt is stored and the turn completes", fallbackClosed, e.users("ext"), e.status("ext"))
		}
	}
}

func TestAHandoffLookupFailureWithAReadableHostStillRecordsTheLimit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	ev := `{"hook_event_name":"StopFailure","session_id":"s-h","prompt_id":"p1","error":"rate_limit","last_assistant_message":"You've hit your session limit · resets 5pm"}`
	e.sql("ALTER TABLE projects RENAME COLUMN handed_off_to TO gone")
	if err := e.p.Process(ctx, body(t, "c", "claude", ev)); err == nil {
		t.Fatal("an unreadable handoff state must fail the event so the inbox retries it")
	}
	if e.status("t1") != "in_flight" || !slices.Equal(e.log.all(), []string{"limit c"}) {
		t.Fatal("the host is readable, so the limit is recorded as usual", e.status("t1"), e.log.all())
	}
	e.sql("ALTER TABLE projects RENAME COLUMN gone TO handed_off_to")
	e.send("c", "claude", ev)
	if e.status("t1") != "failed" {
		t.Fatal("the retry closes the turn", e.status("t1"))
	}
}

func TestALateStopAfterTheFallbackStillStoresAResentPrompt(t *testing.T) {
	t.Parallel()
	ts := func(d time.Duration) string {
		return time.Now().Add(d).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	for _, c := range []struct {
		origin string
		stored bool
	}{{"human", true}, {"task-notification", false}} {
		e := setup(t)
		e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('answered','cc','rc','web','completed','ok',?,?)", ts(-2*time.Hour), ts(-2*time.Hour))
		e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('um','cc','answered','user','現在部 demo','web',?)", ts(-2*time.Hour))
		e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('ext','cc','rc','external','completed_fallback','ok',?,?)", ts(-time.Minute), ts(-30*time.Second))
		e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('fb','cc','ext','assistant','⏺ 畫面備援','terminal_fallback',?)", ts(-30*time.Second))
		e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-x","prompt_id":"p-x","transcript_path":"/Users/me/.claude/projects/x/s.jsonl","last_assistant_message":"背景工作做完了","agm_user_text":"現在部 demo","agm_origin_kind":"`+c.origin+`","agm_origin_at":"`+ts(0)+`"}`)
		want := ""
		if c.stored {
			want = "現在部 demo"
		}
		if got := e.users("ext"); got != want {
			t.Fatal("origin="+c.origin, "stored user text", got)
		}
	}
}

func TestAnUnrelatedWriterBetweenTheUserCountAndTheInsertDoesNotLoseTheResentPrompt(t *testing.T) {
	t.Parallel()
	ts := func(d time.Duration) string {
		return time.Now().Add(d).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('answered','cc','rc','web','completed','ok',?,?)", ts(-2*time.Hour), ts(-2*time.Hour))
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('um','cc','answered','user','現在部 demo','web',?)", ts(-2*time.Hour))
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('ext','cc','rc','external','completed_fallback','ok',?,?)", ts(-time.Minute), ts(-30*time.Second))
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('fb','cc','ext','assistant','⏺ 畫面備援','terminal_fallback',?)", ts(-30*time.Second))
	wrote := armForeignWriter(e, "resent_prompt_after_count_read", "ext")
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-x","prompt_id":"p-x","transcript_path":"/Users/me/.claude/projects/x/s.jsonl","last_assistant_message":"背景工作做完了","agm_user_text":"現在部 demo","agm_origin_kind":"human","agm_origin_at":"`+ts(0)+`"}`)
	if got := wrote(); got == nil || *got {
		t.Fatal("the insert holds the write lock from its read on; the other writer waits", got)
	}
	if e.users("ext") != "現在部 demo" {
		t.Fatal("the resent prompt is stored", e.users("ext"))
	}
}

func TestACompactSessionStartNotesTheCompactionAndClosesTheEmptyTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.host.dir = t.TempDir()
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('ext','cc','rc','external','in_flight','ok',?)", e.ago(time.Minute))
	path := filepath.Join(e.host.dir, "cmp.jsonl")
	lines := `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"auto","preTokens":286047,"postTokens":11362}}` + "\n" +
		`{"type":"system","subtype":"informational","content":"Compacted while idle, before the prompt cache expired"}` + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	start := `{"hook_event_name":"SessionStart","source":"compact","session_id":"s-cmp","transcript_path":"` + path + `"}`
	e.send("c", "claude", start)
	e.send("c", "claude", start)
	if e.status("ext") != "completed" {
		t.Fatal("the empty external turn closes", e.status("ext"))
	}
	if got := e.one("SELECT group_concat(content, '|') FROM (SELECT content FROM messages WHERE turn_id='ext' AND role='system' ORDER BY rowid)"); got != "Claude 閒置壓縮：286K tokens → 摘要 11K tokens" {
		t.Fatal("one compaction note, idempotent", got)
	}
	e.sql("UPDATE messages SET created_at='2026-01-01T00:00:00.000Z' WHERE conversation_id='cc'")
	e.send("c", "claude", `{"hook_event_name":"SessionStart","source":"compact","session_id":"s-cmp","transcript_path":"/Users/me/.claude/projects/x/s.jsonl","agm_compact":{"trigger":"manual","idle":false,"pre_tokens":900}}`)
	if got := e.one("SELECT content FROM messages WHERE conversation_id='cc' ORDER BY created_at DESC, rowid DESC LIMIT 1"); got != "手動 /compact：900 tokens → 摘要" {
		t.Fatal("remote agm_compact is noted", got)
	}
}

func TestATypedCompactCommandTurnIsClosedAndNotedAsManual(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('ext','cc','rc','external','in_flight','ok',?)", e.ago(time.Minute))
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('cmd','cc','ext','user','/compact','hook',?)", e.ago(time.Minute))
	e.send("c", "claude", `{"hook_event_name":"SessionStart","source":"compact","session_id":"s-m","transcript_path":"/Users/me/.claude/projects/x/s.jsonl"}`)
	if e.status("ext") != "completed" {
		t.Fatal("the typed /compact turn closes", e.status("ext"))
	}
	if got := e.notes("ext"); got != "手動 /compact。" {
		t.Fatal("noted as manual", got)
	}
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('busy','cc','rc','web','in_flight','ok',?)", e.ago(0))
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('fix','cc','busy','user','修 bug','web',?)", e.ago(0))
	e.send("c", "claude", `{"hook_event_name":"SessionStart","source":"compact","session_id":"s-m","transcript_path":"/Users/me/.claude/projects/x/s.jsonl"}`)
	if e.status("busy") != "in_flight" {
		t.Fatal("a turn that did not type /compact stays open", e.status("busy"))
	}
}

func TestALocalTranscriptDecidesWhetherTheStopStoresAResentPrompt(t *testing.T) {
	t.Parallel()
	ts := func(d time.Duration) string {
		return time.Now().Add(d).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	line := func(origin, at, text string) string {
		o := ""
		if origin != "" {
			o = `,"origin":{"kind":"` + origin + `"}`
		}
		return `{"type":"user","timestamp":"` + at + `"` + o + `,"message":{"role":"user","content":"` + text + `"}}` + "\n"
	}
	for _, c := range []struct {
		origin, at string
		stored     bool
	}{
		{"human", ts(0), true},
		{"human", ts(-4 * time.Hour), false},
		{"task-notification", ts(0), false},
	} {
		e := setup(t)
		e.host.dir = t.TempDir()
		e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('answered','cc','rc','web','completed','ok',?,?)", ts(-2*time.Hour), ts(-2*time.Hour))
		e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('um','cc','answered','user','現在部 demo','web',?)", ts(-2*time.Hour))
		e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('ext','cc','rc','external','in_flight','ok',?)", ts(-time.Minute))
		path := filepath.Join(e.host.dir, "t-"+c.origin+".jsonl")
		text2 := "現在部 demo"
		if c.origin != "human" {
			text2 = "<task-notification/>"
		}
		if err := os.WriteFile(path, []byte(line("human", c.at, "現在部 demo")+line(c.origin, c.at, text2)), 0o600); err != nil {
			t.Fatal(err)
		}
		e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-x","prompt_id":"p-x","transcript_path":"`+path+`","last_assistant_message":"背景工作做完了"}`)
		got := e.users("ext")
		if c.stored && got != "現在部 demo" || !c.stored && got != "" {
			t.Fatal("origin="+c.origin+" at="+c.at, "stored user text", got)
		}
	}
}

func TestABashLoopSpawnRecordsEveryHint(t *testing.T) {
	t.Parallel()
	e := setup(t)
	stdout := `{"id":"cli:agent:start","result":{"agent":{"pane_id":"w1:p2"}}}` + "\n" +
		`{"id":"cli:pane:split","result":{"pane":{"pane_id":"w1:p3"}}}` + "\n" +
		`{"id":"cli:agent:start","result":{"agent":{"pane_id":"w1:p4"}}}` + "\n"
	b, err := json.Marshal(map[string]any{
		"hook_event_name": "PostToolUse",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": "for n in a b c; do herdr agent start $n --kind claude; done"},
		"tool_response":   map[string]any{"stdout": stdout, "stderr": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.send("c", "claude", string(b))
	if got := e.one("SELECT group_concat(pane_id, ',') FROM (SELECT pane_id FROM spawn_hints WHERE bot_id='c' ORDER BY pane_id)"); got != "w1:p2,w1:p3,w1:p4" {
		t.Fatal("every herdr response in one Bash output is a hint", got)
	}
}

func TestAnUnknownTurnWhosePromptTheCLIWrappedAsPastedContentIsStillClaimed(t *testing.T) {
	t.Parallel()
	e := setup(t)
	prompt := `這段文字裡有字面的 <pasted_content id="1234">x</pasted_content id="1234"> 標籤，請只回覆 OK 兩個字母。`
	e.unknown("t1", "rc", "cc", "web", prompt)
	e.host.dir = t.TempDir()
	raw, err := os.ReadFile(filepath.Join("testdata", "claude_2.1.278_pasted_content.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	log := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if !strings.Contains(log[8], `<\\pasted_content id=\"1234\">`) {
		t.Fatal("fixture line 8 is the CLI-escaped and re-wrapped form")
	}
	path := filepath.Join(e.host.dir, "t.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(log[8:], "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"2c0bdae3-b75f-4dad-a24c-ed9b751cb14d","prompt_id":"p-pc","transcript_path":"`+path+`","last_assistant_message":"OK"}`)
	if e.status("t1") != "completed" || e.one("SELECT delivery FROM turns WHERE id='t1'") != "ok" {
		t.Fatal("the same prompt: claimed and promoted to ok", e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc' AND origin='external'") != "0" {
		t.Fatal("no extra external turn")
	}
}

func TestClaudeReadsThePromptFromTheTranscriptBeforeClaimingAnUnknownTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rc", "cc", "web", "跑一次測試")
	e.host.dir = t.TempDir()
	path := filepath.Join(e.host.dir, "t.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"role":"user","content":"跑一次測試"}}`+"\n"+`{"type":"user","message":{"role":"user","content":"算了，先幫我看 README"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","transcript_path":"`+path+`","last_assistant_message":"hook reply"}`)
	if e.status("t1") != "in_flight" {
		t.Fatal("the transcript's last user message is another sentence: not claimed", e.status("t1"))
	}
}

func TestStopHookResolvesUnknownDeliveryWhenItCompletesATurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t1','cc','rc','web','in_flight','unknown',?)", e.ago(0))
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"native-session","prompt_id":"native-turn","last_assistant_message":"hook reply"}`)
	if e.status("t1") != "completed" || e.one("SELECT delivery FROM turns WHERE id='t1'") != "ok" {
		t.Fatal("completed and promoted to ok", e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='assistant'") != "1" {
		t.Fatal("one assistant reply")
	}
}

func TestAHookThatCompletesAResentUnverifiedTurnMarksItsDeliveryVerified(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, auto_resend, resend_count, created_at) VALUES ('t1','cc','rc','web','in_flight','ok',0,0,1,?)", e.ago(0))
	if e.verified("t1") != "0" || e.status("t1") != "in_flight" {
		t.Fatal("before any hook: unverified and in flight")
	}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"native-session","prompt_id":"native-turn","last_assistant_message":"hook reply"}`)
	if e.status("t1") != "completed" || e.verified("t1") != "1" || e.one("SELECT native_turn_id FROM turns WHERE id='t1'") != "native-turn" {
		t.Fatal("the hook is the after-the-fact evidence", e.status("t1"), e.verified("t1"))
	}
}

func TestAToolHookAfterDeliveryVerifiesAnInFlightTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivery_verified, auto_resend, resend_count, delivered_at, created_at) VALUES ('t1','cc','rc','web','in_flight','ok',0,0,1,'2026-10-14T08:35:33.557Z',?)", e.ago(0))
	tool := `{"hook_event_name":"PostToolUse","tool_name":"Read","tool_input":{},"tool_response":{}}`
	e.sendAt("c", "claude", tool, "2026-10-14T08:35:20Z")
	if e.verified("t1") != "0" {
		t.Fatal("tool activity before the send does not count")
	}
	e.sendAt("c", "claude", tool, "2026-10-14T08:35:43Z")
	if e.verified("t1") != "1" || e.status("t1") != "in_flight" {
		t.Fatal("a tool run after the send is the receipt, and the turn stays open", e.verified("t1"), e.status("t1"))
	}
}

func TestOnlyALateHookThatBindsANativeTurnIDVerifiesAFallbackTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.fallback("f", "rc", "cc", "web", "x")
	e.sql("UPDATE turns SET delivery_verified=0, auto_resend=0, resend_count=1 WHERE id='f'")
	e.say("fb", "cc", "f", "assistant", "備援抓的回覆", "terminal_fallback")
	if e.verified("f") != "0" {
		t.Fatal("the fallback closed with no hook evidence")
	}
	if err := e.fill(e.turnRow("f"), "", strp("s1"), nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if e.verified("f") != "0" {
		t.Fatal("a session id alone is not evidence for this turn")
	}
	if err := e.fill(e.turnRow("f"), "", strp("s1"), strp("n1"), nil, true); err != nil {
		t.Fatal(err)
	}
	if e.verified("f") != "1" {
		t.Fatal("a hook bound to the native turn id counts as delivered", e.verified("f"))
	}
}

func TestALateStopHookDoesNotResurrectATurnThatInterruptAlreadyFailed(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t1','cc','rc','web','failed','ok',?)", e.ago(0))
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"native-session","prompt_id":"native-turn","last_assistant_message":"遲到的回覆"}`)
	if e.status("t1") != "failed" {
		t.Fatal("a turn already failed by the interrupt is not revived by a late hook", e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='assistant'") != "0" {
		t.Fatal("the late reply does not attach to the closed turn")
	}
	if e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc' AND origin='external'") != "1" {
		t.Fatal("the reply is kept as one new external turn")
	}
}

func TestALateStopHookDoesNotResurrectATurnWhoseRunReconcileAlreadyExited(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t1','cc','rc','web','in_flight','ok',?)", e.ago(0))
	e.sql("UPDATE turns SET status='failed', completed_at=? WHERE id='t1'", e.ago(0))
	e.sql("UPDATE runs SET state='exited' WHERE id='rc'")
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"native-session","prompt_id":"native-turn","last_assistant_message":"遲到的回覆"}`)
	if e.status("t1") != "failed" {
		t.Fatal("an exited run's old session cannot revive its turn", e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='assistant'") != "0" {
		t.Fatal("the late reply does not attach to the closed turn")
	}
}

func TestStopHookFindsTheOpenExternalTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','cc','rc','external','in_flight','ok',?)", e.ago(0))
	found, err := e.p.inFlight(ctx, "rc")
	if err != nil || found == nil {
		t.Fatal("the external turn is claimed", err)
	}
	if found.ID != "t" || found.Origin != "external" || found.Delivery != "ok" {
		t.Fatal("the claimed turn", found.ID, found.Origin, found.Delivery)
	}
	e.sql("UPDATE turns SET status='completed', completed_at=?, native_turn_id='u' WHERE id='t' AND status='in_flight'", e.ago(0))
	if found, _ := e.p.inFlight(ctx, "rc"); found != nil {
		t.Fatal("a completed turn is no longer in flight")
	}
}

func TestTurnUserMessagesReturnsTheScrapedEcho(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','cc','rc','external','in_flight','ok',?)", e.ago(0))
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m','cc','t','user','echo 1','hook',?)", e.ago(0))
	have := []string{e.users("t")}
	if have[0] != "echo 1" {
		t.Fatal("the turn's user messages", have)
	}
	if hookrecv.HookUserIsNew(have, "echo 1") || !hookrecv.HookUserIsNew(have, "echo 2") {
		t.Fatal("dedup against the echo")
	}
}

func TestASupplementTypedMidTurnDoesNotStealTheTurnsReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.unknown("t1", "rc", "cc", "web", "跑一次測試")
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('u1','cc','t1','user','跑一次測試','web',?)", e.ago(2*time.Minute))
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, sent_via, created_at) VALUES ('s1','cc','t1','user','順便把 log 也貼上來','web','supplement',?)", e.ago(time.Minute))
	e.host.dir = t.TempDir()
	path := filepath.Join(e.host.dir, "t.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"role":"user","content":"跑一次測試"}}`+"\n"+`{"type":"user","message":{"role":"user","content":"順便把 log 也貼上來"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-supp","prompt_id":"p-supp","transcript_path":"`+path+`","last_assistant_message":"測試過了，log 在這"}`)
	if e.status("t1") != "completed" || e.one("SELECT delivery FROM turns WHERE id='t1'") != "ok" {
		t.Fatal("claimed after the supplement", e.status("t1"))
	}
	if e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc' AND origin='external'") != "0" {
		t.Fatal("no external turn")
	}
	if got := e.one("SELECT group_concat(role || ':' || content || ':' || turn_id, ' | ') FROM (SELECT role, content, turn_id FROM messages WHERE conversation_id='cc' ORDER BY created_at, rowid)"); got != "user:跑一次測試:t1 | user:順便把 log 也貼上來:t1 | assistant:測試過了，log 在這:t1" {
		t.Fatal("two user messages and the reply on the original turn", got)
	}
}

func steeredThenEchoed(t *testing.T, completedAgo time.Duration, onLedger bool) (owner, steered, done, origin string) {
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('done','cc','rc','web','completed','ok',?,?)", e.ago(time.Minute), e.ago(completedAgo))
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, sent_via, created_at) VALUES ('steer','cc','done','user','改方向','web','supplement',?)", e.ago(completedAgo))
	if onLedger {
		e.sql("INSERT INTO codex_steers (bot_id, client_request_id, turn_id, text_hash, delivery, message_id, created_at) VALUES ('c','k-steer','done','h','ok','steer',?)", e.ago(completedAgo))
	}
	b := submitBody(t, "改方向", "p-new")
	at := e.ago(0)
	b.ReceivedAt = &at
	if err := e.p.Process(ctx, b); err != nil {
		t.Fatal(err)
	}
	owner = e.one("SELECT turn_id FROM messages WHERE id='steer'")
	origin = e.one("SELECT origin FROM turns WHERE id=?", owner)
	return owner, "steer", "done", origin
}

func TestASteeredSentenceThatClaudeRunsAfterItsTurnEndedAppearsOnce(t *testing.T) {
	t.Parallel()
	owner, _, done, origin := steeredThenEchoed(t, 5*time.Second, true)
	if owner == done {
		t.Fatal("the supplement moves to the new turn")
	}
	if origin != "external" {
		t.Fatal("the new turn is external", origin)
	}
}

func TestASupplementOffTheSteerLedgerIsNotMoved(t *testing.T) {
	t.Parallel()
	owner, _, done, _ := steeredThenEchoed(t, 5*time.Second, false)
	if owner != done {
		t.Fatal("a supplement off the ledger stays on its turn")
	}
}

func TestAnOldSteeredSentenceTypedAgainMinutesLaterIsNotMoved(t *testing.T) {
	t.Parallel()
	owner, _, done, _ := steeredThenEchoed(t, 180*time.Second, true)
	if owner != done {
		t.Fatal("three minutes after the end is not the same steer")
	}
}

type afterTurnBodies struct {
	Host
	bodies *[]hookrecv.HookBody
}

func (h afterTurnBodies) AfterTurnEnd(ctx context.Context, body hookrecv.HookBody, run *string, turn string) error {
	*h.bodies = append(*h.bodies, body)
	return h.Host.AfterTurnEnd(ctx, body, run, turn)
}

func afterTurnCalls(e env) []string {
	var out []string
	for _, c := range e.log.all() {
		if strings.HasPrefix(c, "after_turn_end ") {
			out = append(out, c)
		}
	}
	return out
}

func TestAFinishedAskOfAStopLandsOnceAfterTurnEndRunsOncePerAcceptedStop(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('ext','cc','rc','external','in_flight','ok',?)", e.ago(time.Minute))
	stop := `{"hook_event_name":"Stop","session_id":"s-ask","prompt_id":"p-ask","last_assistant_message":"好"}`
	e.send("c", "claude", stop)
	e.send("c", "claude", stop)
	if got := afterTurnCalls(e); !slices.Equal(got, []string{"after_turn_end rc ext"}) {
		t.Fatal("the accepted Stop runs the post-turn step once; a replay does not", got)
	}
}

func TestAnAskAnsweredInAnExternalTurnIsPassedToTheTurnThatStopOpened(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE turns SET status='completed', completed_at=? WHERE id='old'", e.ago(10*time.Minute))
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('old','cc','rc','web','completed','ok',?,?)", e.ago(10*time.Minute), e.ago(10*time.Minute))
	var bodies []hookrecv.HookBody
	e.p.Host = afterTurnBodies{Host: e.p.Host, bodies: &bodies}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-ask","prompt_id":"p-ask","last_assistant_message":"好"}`)
	opened := e.one("SELECT id FROM turns WHERE conversation_id='cc' AND origin='external' ORDER BY created_at DESC, rowid DESC LIMIT 1")
	if opened == "old" || opened == "" {
		t.Fatal("the Stop opened a new external turn", opened)
	}
	if got := afterTurnCalls(e); !slices.Equal(got, []string{"after_turn_end rc " + opened}) {
		t.Fatal("the post-turn step is given the turn the Stop opened", got)
	}
	if len(bodies) != 1 {
		t.Fatal("the body reaches the post-turn step", len(bodies))
	}
}

func TestAPostToolUseWithNoTurnInFlightDoesNotPinTheQuestionToAnOldTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE turns SET status='completed', completed_at=? WHERE id='old'", e.ago(10*time.Minute))
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('old','cc','rc','web','completed','ok',?,?)", e.ago(10*time.Minute), e.ago(10*time.Minute))
	qs := `[{"question":"要不要？","header":"確認","options":[]}]`
	e.send("c", "claude", `{"hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_use_id":"external-tool-use","tool_input":{"questions":`+qs+`},"tool_response":{"answers":{"要不要？":"要"}}}`)
	if e.one("SELECT COUNT(*) FROM messages WHERE id LIKE 'ask:%' AND turn_id='old'") != "0" || len(afterTurnCalls(e)) != 0 {
		t.Fatal("with no turn in flight the answer is not pinned to the old turn yet", afterTurnCalls(e))
	}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-ask","prompt_id":"p-ask","last_assistant_message":"好"}`)
	opened := e.one("SELECT id FROM turns WHERE conversation_id='cc' AND origin='external' ORDER BY created_at DESC, rowid DESC LIMIT 1")
	if got := afterTurnCalls(e); !slices.Equal(got, []string{"after_turn_end rc " + opened}) {
		t.Fatal("the Stop's post-turn step gets the external turn", got)
	}
}

func TestAnAskCarriedByAStopIsHandedToThePostTurnStep(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.host.dir = t.TempDir()
	e.sql("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t1','cc','rc','web','in_flight','ok',?)", e.ago(time.Minute))
	qs := `[{"question":"拋單怎麼處理？","header":"拋單倉庫","options":[]}]`
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('p1','cc','t1','user','做 WA 流程','web',?)", e.ago(time.Minute))
	e.send("c", "claude", `{"hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_use_id":"t1","tool_input":{"questions":`+qs+`},"tool_response":{"answers":{"拋單怎麼處理？":"拿掉拋單"}}}`)
	e.send("c", "claude", `{"hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_use_id":"t1","tool_input":{"questions":`+qs+`},"tool_response":{"answers":{"拋單怎麼處理？":"拿掉拋單"}}}`)
	if e.one("SELECT COUNT(*) FROM messages WHERE id LIKE 'ask:%'") != "1" {
		t.Fatal("a live PostToolUse answer is recorded once, without a transcript")
	}
	e.send("c", "claude", `{"hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_use_id":"t9","tool_input":{"questions":`+qs+`},"tool_response":"something claude changed"}`)
	if e.one("SELECT COUNT(*) FROM messages WHERE id LIKE 'ask:%'") != "1" {
		t.Fatal("an unreadable answer is not recorded")
	}
	var bodies []hookrecv.HookBody
	e.p.Host = afterTurnBodies{Host: e.p.Host, bodies: &bodies}
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"s-carry","prompt_id":"p-carry","transcript_path":"/Users/me/none.jsonl","last_assistant_message":"好","agm_asks":[{"id":"t1","at":"2026-10-14T08:35:43Z","items":[{"header":"拋單倉庫","question":"拋單怎麼處理？","answer":"拿掉拋單"}]},{"id":"t9","at":"2026-10-14T08:35:43Z","items":[{"question":"要不要？","answer":null}]}]}`)
	if len(bodies) != 1 {
		t.Fatal("the Stop reaches the post-turn step", len(bodies))
	}
	carried, ok := bodies[0].Payload.(map[string]any)["agm_asks"].([]any)
	if !ok || len(carried) != 2 {
		t.Fatal("the carried asks are passed through to the post-turn step", bodies[0].Payload)
	}
}

func TestAHookThatLosesTheCASToTheFallbackAddsNoSecondReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	e.say("fb", "cc", "t1", "assistant", "from the pane", "terminal_fallback")
	e.sql("UPDATE messages SET incomplete=1 WHERE id='fb'")
	e.sql(`CREATE TRIGGER fallback_wins BEFORE UPDATE OF status ON turns
WHEN OLD.status='in_flight' AND NEW.status='completed'
BEGIN
  UPDATE turns SET status='completed_fallback', completed_at=NEW.completed_at WHERE id=OLD.id;
  SELECT RAISE(IGNORE);
END`)
	e.send("c", "claude", `{"hook_event_name":"Stop","session_id":"native-session","prompt_id":"native-turn","last_assistant_message":"from the hook"}`)
	if e.status("t1") != "completed" {
		t.Fatal("the hook's reply supersedes the fallback's claim", e.status("t1"))
	}
	if got := e.nativeIDs("t1"); got != "native-session|native-turn" {
		t.Fatal("the ids land on that turn, so a retry dedups", got)
	}
	if got := e.one("SELECT group_concat(id || '|' || source || '|' || content || '|' || incomplete, ',') FROM messages WHERE turn_id='t1' AND role='assistant'"); got != "fb|hook|from the hook|0" {
		t.Fatal("one answer, not two: the fallback's row is overwritten in place", got)
	}
	if e.one("SELECT COUNT(*) FROM turns WHERE conversation_id='cc'") != "1" {
		t.Fatal("no external turn for the dropped payload")
	}
}

func TestMuseClaudeStatusLineNeverWritesClaudeQuota(t *testing.T) {
	t.Parallel()
	e := setup(t)
	payload := `{"hook_event_name":"StatusLine","status_line":" 5h:80% ","session_id":"s9","rate_limits":{"five_hour":{"used_percentage":42}}}`
	quotaCalls := func() int {
		n := 0
		for _, l := range e.log.all() {
			if strings.HasPrefix(l, "quota ") {
				n++
			}
		}
		return n
	}
	e.send("c", "claude", payload)
	if quotaCalls() != 1 {
		t.Fatal("plan claude statusline must write quota (control)", e.log.all())
	}
	e.sql("UPDATE bots SET kind='muse-claude', model='muse-ember-1.1-api' WHERE id='c'")
	e.send("c", "claude", payload)
	if quotaCalls() != 1 {
		t.Fatalf("muse-claude statusline must never write Claude quota: %v", e.log.all())
	}
	if got := e.one("SELECT status_line FROM runs WHERE id='rc'"); got != "5h:80%" {
		t.Fatal("statusline itself must still land on the run", got)
	}
}
