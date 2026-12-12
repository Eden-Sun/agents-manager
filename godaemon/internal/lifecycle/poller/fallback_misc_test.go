package poller

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const aReply = "❯ 派工\n⏺ 上一則的回覆 ALPHA\n✻ Worked for 5s · done 1:07 AM\n──────\n❯\n"

func (e *fbEnv) stopHookCloses(turn string) {
	e.t.Helper()
	if err := e.store.Write(e.ctx, func(q db.CoreConn) error {
		o, err := turnctl.SetStatusOn(e.ctx, q, turn, "in_flight", "completed", "test：Stop hook")
		if err == nil && o.Kind != turnctl.Applied {
			e.t.Fatalf("not applied: %v", o)
		}
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestAFallbackOnlyClosesTheTurnItWasAskedAbout(t *testing.T) {
	e := newFB(t)
	bot := e.bot("armed", "claude")
	run := e.fakeRun(bot)
	e.setScreen(bot, aReply)
	a := e.aTurn(bot, run, "in_flight")
	e.stopHookCloses(a)
	b := e.aTurn(bot, run, "in_flight")
	if e.try(run, a) {
		t.Fatal("問的是 A，在飛的是 B：不收")
	}
	ok, err := e.fb.TryFallback(e.ctx, ports.RunID(run), nil)
	if err != nil || ok {
		t.Fatalf("排定當下沒有回合在飛，在飛的是後來才開的 B：不收 %v %v", ok, err)
	}
	eq(t, e.status(b), "in_flight", "status")
	if got := e.strings("SELECT content FROM messages WHERE conversation_id=? AND role='assistant'", e.conv(bot)); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if !e.try(run, b) {
		t.Fatal("問的就是 B：照舊收")
	}
	eq(t, e.status(b), "completed_fallback", "status")
}

const pongScreen = "❯ Reply with PONG\n⏺ PONG\n✻ Worked for 5s · done 1:07 AM\n──────\n❯\n"

func TestAPromptLessExternalTurnDoesNotStoreThePreviousReplyAgain(t *testing.T) {
	e := newFB(t)
	bot := e.bot("polled", "claude")
	run := e.fakeRun(bot)
	conv := e.conv(bot)
	first := e.aTurn(bot, run, "in_flight")
	e.exec("UPDATE turns SET prompt_text=NULL WHERE id=?", first)
	e.insertMessage(conv, &first, "user", "Reply with PONG", "web")
	e.setScreen(bot, pongScreen)
	if !e.try(run, first) {
		t.Fatal("not closed")
	}
	replies := func() []string {
		return e.strings("SELECT content FROM messages WHERE conversation_id=? AND role='assistant'", conv)
	}
	if !slices.Equal(replies(), []string{"PONG"}) {
		t.Fatalf("%v", replies())
	}
	open := func(origin string) string {
		e.exec("UPDATE runs SET last_read_tail_hash='nope' WHERE id=?", run)
		id := db.NewULID()
		e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES (?,?,?,?,'in_flight','ok',?)", id, conv, run, origin, db.Now())
		return id
	}
	ext := open("external")
	if !e.try(run, ext) {
		t.Fatal("回合照樣收掉")
	}
	eq(t, e.status(ext), "completed_fallback", "status")
	if !slices.Equal(replies(), []string{"PONG"}) {
		t.Fatalf("同一段回覆不能存第二次: %v", replies())
	}
	web := open("web")
	e.insertMessage(conv, &web, "user", "Reply with PONG", "web")
	if !e.try(run, web) {
		t.Fatal("not closed")
	}
	if !slices.Equal(replies(), []string{"PONG", "PONG"}) {
		t.Fatalf("有人送 prompt 的回合回一樣的話要照存: %v", replies())
	}
}

const grokTicketScreen = "┃  You hit your weekly limit.\n┃\n┃  1 (○) Upgrade tier      Upgrade to a higher tier for more usage\n┃  2 (○) Buy more credits  Purchase credits to keep using Grok Build\n┃  3 (○) Try Again         Resubmit the last prompt once you have usage again\n┃\n┃  ↑/↓ navigate · y copy\nEnter:submit\nTab:next answer  |  Esc:scrollback  |  Shift+x:dismiss\n"

func TestTheFallbackDoesNotStoreTheLimitScreenAsTheReply(t *testing.T) {
	for _, scr := range []string{grokTicketScreen, fixtureText(t, "grok_limit_hit.txt")} {
		e := newFB(t)
		bot := e.bot("gk", "grok")
		run, turn := e.inFlight(bot)
		e.setScreen(bot, scr)
		if !e.try(run, turn) {
			t.Fatal("not closed")
		}
		eq(t, e.status(turn), "failed", "撞限是失敗的回合，不是 completed_fallback")
		eq(t, e.one("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='assistant'", turn), "0", "選單的字不是 agent 的回覆")
		if len(e.host.marked) != 1 || !strings.HasPrefix(e.host.marked[0], "codex:"+bot+":") {
			t.Fatalf("派工看得到 grok 已用完: %v", e.host.marked)
		}
	}
}

func TestATurnThatOnlyQuotesTheLimitScreenFinishesNormally(t *testing.T) {
	quoted := "❯ cat fixtures/grok_limit_hit.txt\n" + fixtureText(t, "grok_limit_hit.txt") + "\n⏺ 這是 fixture，我在讀它。\n────\n❯\n────\n"
	e := newFB(t)
	bot := e.bot("gk", "grok")
	run, turn := e.inFlight(bot)
	e.setScreen(bot, quoted)
	if !e.try(run, turn) {
		t.Fatal("not closed")
	}
	eq(t, e.status(turn), "completed_fallback", "正常做完，不是撞限")
	if len(e.host.marked) != 0 {
		t.Fatalf("額度沒被標: %v", e.host.marked)
	}
}

func TestAFallbackThatCannotReadWhatWasSentClosesNothing(t *testing.T) {
	e := newFB(t)
	bot := e.bot("polled", "claude")
	run, turn := e.inFlight(bot)
	e.exec("UPDATE turns SET prompt_text=NULL WHERE id=?", turn)
	e.insertMessage(e.conv(bot), &turn, "user", "Reply with PONG", "web")
	e.setScreen(bot, pongScreen)
	unreadable := true
	e.fb.d.Echo = func(ctx context.Context, id ports.TurnID) ([]string, error) {
		if unreadable {
			return nil, errors.New("no such table: messages")
		}
		return TurnEchoTexts(ctx, e.store, id)
	}
	e.fb.d.Race = func(point, id string) {
		if point == "fallback_after_echo" && id == turn {
			unreadable = false
		}
	}
	tid := ports.TurnID(turn)
	if _, err := e.fb.TryFallback(e.ctx, ports.RunID(run), &tid); err == nil {
		t.Fatal("讀不到送了什麼是錯，不是「什麼都沒送」")
	}
	eq(t, e.status(turn), "in_flight", "status")
	unreadable = false
	if !e.try(run, turn) {
		t.Fatal("讀得到了：照常收")
	}
	eq(t, e.one("SELECT content FROM messages WHERE turn_id=? AND role='assistant'", turn), "PONG", "reply")
}

func TestAMuseTurnWithoutAStopStillCompletesFromTheScreen(t *testing.T) {
	e := newFB(t)
	bot := e.bot("screen-only", "muse")
	run := e.fakeRun(bot)
	turn := e.aTurn(bot, run, "in_flight")
	e.exec("UPDATE turns SET prompt_text='Do the test' WHERE id=?", turn)
	e.setScreen(bot, "❯ Do the test\n\n◆ Screen-only reply.\n\n◆ Worked for 2s\n\n────────\n❯ \n────────\n  muse-ember-1.1 · high\n")
	if !e.try(run, turn) {
		t.Fatal("the screen should close the turn")
	}
	eq(t, e.status(turn), "completed_fallback", "status")
	if got := e.strings("SELECT content FROM messages WHERE turn_id=? AND source='terminal_fallback'", turn); !slices.Equal(got, []string{"Screen-only reply."}) {
		t.Fatal(got)
	}
}
