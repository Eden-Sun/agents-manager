package start

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestWithdrawnNoteQuotesTheFirstTwentyCharsAndSaysItWentBackToTheInput(t *testing.T) {
	for _, c := range []struct {
		text  string
		await bool
		want  string
	}{
		{"分析後派給child", false, "已撤回「分析後派給child」：還沒送出，已放回輸入框。"},
		{"一二三四五六七八九十\n一二三四五六七八九十多", true, "已撤回「一二三四五六七八九十 一二三四五六七八九…」：bot 還沒起來，這則還沒送出，已放回輸入框。"},
		{"  ", false, "已撤回這一則：還沒送出，已放回輸入框。"},
	} {
		if got := WithdrawnNote(c.text, c.await); got != c.want {
			t.Fatalf("got %q, want %q", got, c.want)
		}
	}
}

func waitingTurn(e *env, bot db.Bot, crid string) string {
	id := db.NewULID()
	conv := e.conv(bot.ID)
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, created_at, prompt_text, awaits_start) VALUES (?,?,'web','queued','pending',?,?,?,1)", id, conv, crid, db.Now(), "起來後幫我跑一次測試")
	e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,?,?,'user',?,'web',?)", db.NewULID(), conv, id, "起來後幫我跑一次測試", db.Now())
	return id
}

func isConflict(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcConflict
}

func TestWithdrawRefusesAnythingButASendStillWaitingForItsBot(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("withdraw", "claude")
	turn := waitingTurn(e, bot, "crid-w")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r1',?,'running','idle',?)", bot.ID, db.Now())
	e.exec("UPDATE turns SET status='in_flight', run_id='r1' WHERE id=?", turn)
	if _, err := e.svc.WithdrawTurn(ctx, turn); !isConflict(err) {
		t.Fatal("已經送出去的撤不回來", err)
	}
	sameList(t, e.values("SELECT status FROM turns WHERE id=?", turn), []string{"in_flight"})
	other := e.bot("agm-queued", "claude")
	agm := db.NewULID()
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES (?,?,'web','queued','pending','派工',?)", agm, e.conv(other.ID), db.Now())
	if _, err := e.svc.WithdrawTurn(ctx, agm); !isConflict(err) {
		t.Fatal("AGM 的派工不歸這裡撤", err)
	}
	var lc *ports.LcError
	if _, err := e.svc.WithdrawTurn(ctx, "no-such-turn"); !errors.As(err, &lc) || lc.Kind != ports.LcNotFound {
		t.Fatal(err)
	}
}

func TestWithdrawingAWaitingSendReturnsItsTextAndAttachmentsOnce(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("withdraw-ok", "claude")
	turn := waitingTurn(e, bot, "crid-ok")
	e.exec(`UPDATE messages SET attachments_json='[{"id":"a1","name":"x.png","mime":"image/png","size":1,"path":"/tmp/x.png"}]' WHERE turn_id=?`, turn)
	got, err := e.svc.WithdrawTurn(ctx, turn)
	if err != nil || got.Text != "起來後幫我跑一次測試" || len(got.Attachments) != 1 || got.Attachments[0] != "a1" {
		t.Fatal(got, err)
	}
	sameList(t, e.values("SELECT status||'/'||delivery FROM turns WHERE id=?", turn), []string{"failed/failed"})
	if n := e.count("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='system' AND content LIKE '%已撤回「%' AND content LIKE '%已放回輸入框%'", turn); n != 1 {
		t.Fatal(n)
	}
	if _, err := e.svc.WithdrawTurn(ctx, turn); !isConflict(err) {
		t.Fatal("撤掉的不能再取消一次", err)
	}
}

func TestWithdrawRelayQueuedTurnReturnsNoTextAndNoDraftNote(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("relay-withdraw", "claude")
	conv := e.conv(bot.ID)
	turn := db.NewULID()
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, created_at, queue_class, awaits_idle) VALUES (?,?,'external','queued','pending','relay-crid',?,'relay',1)", turn, conv, db.Now())
	e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, created_at) VALUES (?,?,?,'user','其他 bot 派來的排隊訊息','web','sender-bot',?)", db.NewULID(), conv, turn, db.Now())
	got, err := e.svc.WithdrawTurn(ctx, turn)
	if err != nil || got.Text != "" || len(got.Attachments) != 0 {
		t.Fatal(got, err)
	}
	sameList(t, e.values("SELECT status||'/'||delivery FROM turns WHERE id=?", turn), []string{"failed/failed"})
	if n := e.count("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='system' AND content LIKE '%放回輸入框%'", turn); n != 0 {
		t.Fatal(n)
	}
	if _, err := e.svc.WithdrawTurn(ctx, turn); !isConflict(err) {
		t.Fatal("撤掉的不能再取消一次", err)
	}
}

func TestOnlyTheVerifiedSenderMayWithdrawItsQueuedRelay(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("target", "claude")
	conv := e.conv(bot.ID)
	turn := db.NewULID()
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES (?,?,'web','queued','pending',?)", turn, conv, db.Now())
	e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, relay_unverified, created_at) VALUES (?,?,?,'user','x','web','sender',0,?)", db.NewULID(), conv, turn, db.Now())
	if err := e.svc.WithdrawTurnBySender(ctx, turn, "someone-else"); !isConflict(err) {
		t.Fatal(err)
	}
	if err := e.svc.WithdrawTurnBySender(ctx, turn, "sender"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.WithdrawTurnBySender(ctx, turn, "sender"); !isConflict(err) {
		t.Fatal("already revoked", err)
	}
}

func TestNoteRunGoneKeepsTheFirstReasonAndSkipsAStartInProgress(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("waiting", "claude")
	turn := waitingTurn(e, bot, "crid-gone")
	mark := e.svc.beginStarting(bot.ID)
	if mark == nil || e.svc.beginStarting(bot.ID) != nil {
		t.Fatal("同一顆不疊兩次啟動")
	}
	e.svc.NoteRunGone(ctx, bot.ID, "它的 run 已經結束")
	sameList(t, ptrs(e.strings("SELECT start_error FROM turns WHERE id=?", turn)), []string{"<nil>"})
	mark.release()
	if e.svc.InProgress(bot.ID) {
		t.Fatal("released")
	}
	e.svc.setStartError(ctx, bot.ID, sp("找不到 claude"), false)
	e.svc.NoteRunGone(ctx, bot.ID, "它的 run 已經結束")
	sameList(t, ptrs(e.strings("SELECT start_error FROM turns WHERE id=?", turn)), []string{"找不到 claude"})
	if e.seen("turn:"+turn) != 1 {
		t.Fatal("only a changed reason announces the turn", e.events)
	}
	e.svc.setStartError(ctx, bot.ID, nil, false)
	sameList(t, ptrs(e.strings("SELECT start_error FROM turns WHERE id=?", turn)), []string{"<nil>"})
}

func TestWithdrawWaitingTxRevokesEveryWaitingSendWithTheStopReason(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("stop", "claude")
	a := waitingTurn(e, bot, "c1")
	b := db.NewULID()
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, queue_class, created_at, awaits_start) VALUES (?,?,'web','queued','pending','relay',?,1)", b, e.conv(bot.ID), db.Now())
	other := waitingTurn(e, e.bot("other", "claude"), "c3")
	var got []WithdrawnWaiting
	if err := e.store.Write(ctx, func(q db.CoreConn) (err error) {
		got, err = WithdrawWaitingTx(ctx, q, bot.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatal(got)
	}
	for _, id := range []string{a, b} {
		if n := e.count("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='system' AND content LIKE 'bot 已被停止%'", id); n != 1 {
			t.Fatal(id, n)
		}
	}
	sameList(t, e.values("SELECT status FROM turns WHERE id=?", other), []string{"queued"})
}

func TestFlushIfRunningWaitsForStartingAndStopsWhenTheRunIsGone(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("flush", "claude")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r1',?,'starting','unknown',?)", bot.ID, db.Now())
	if e.svc.FlushIfRunning(ctx, bot.ID, "r1") {
		t.Fatal("還在 starting：繼續等")
	}
	e.exec("UPDATE runs SET state='running' WHERE id='r1'")
	if !e.svc.FlushIfRunning(ctx, bot.ID, "r1") || len(e.flushed) != 1 {
		t.Fatal("收成 running：叫 flush")
	}
	if !e.svc.FlushIfRunning(ctx, bot.ID, "gone") || len(e.flushed) != 1 {
		t.Fatal("run 不在了：不必再等、也不叫 flush")
	}
}

func TestFailureTextPrefersHintThenMessageThenReason(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{notFound("bot"), "找不到 bot"},
		{bad("壞了"), "壞了"},
		{conflict("r", map[string]any{"hint": "h", "message": "m"}), "h"},
		{conflict("r", map[string]any{"message": "m"}), "m"},
		{conflict("r", nil), "r"},
		{&ports.LcError{Kind: ports.LcForbidden}, "啟動被拒絕"},
	} {
		if got := failureText(c.err); got != c.want {
			t.Fatalf("%v: %q", c.err, got)
		}
	}
}
