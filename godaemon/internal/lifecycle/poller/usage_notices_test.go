package poller

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type noticeHost struct {
	*fbHost
	e       *fbEnv
	markErr error
}

func (h noticeHost) InsertSystemNotice(ctx context.Context, conv, notice string) error {
	h.e.insertMessage(conv, nil, "system", notice, "system")
	return nil
}

func (h noticeHost) MarkCodexLimitHit(ctx context.Context, bot db.Bot, line string) error {
	if err := h.fbHost.MarkCodexLimitHit(ctx, bot, line); err != nil {
		return err
	}
	return h.markErr
}

func (e *fbEnv) capture(bot, run string, markErr error) error {
	return CaptureCodexUsageNotices(e.ctx, NoticeDeps{DB: e.store, Banners: e.banners, Host: noticeHost{fbHost: e.host, e: e, markErr: markErr}}, ports.BotID(bot), ports.RunID(run))
}

const (
	footerQuota = "  gpt-6-astra medium · /private/tmp · Context 0% used · 5h 100% left · weekly 66% left"
	farLimit    = "■ You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2099 6:43 PM."
	grokTicket  = "┃  You hit your weekly limit.\n┃\n┃  1 (○) Upgrade tier      Upgrade to a higher tier for more usage\n┃  2 (○) Buy more credits  Purchase credits to keep using Grok Build\n┃  3 (○) Try Again         Resubmit the last prompt once you have usage again\n┃\n┃  ↑/↓ navigate · y copy\nEnter:submit\nTab:next answer  |  Esc:scrollback  |  Shift+x:dismiss\n"
)

func (e *fbEnv) limitTurn(kind, screen string) (bot, run, turn string) {
	bot = e.bot("cx", kind)
	run = e.fakeRun(bot)
	turn = e.aTurn(bot, run, "in_flight")
	e.setScreen(bot, screen)
	return
}

func TestATurnThatOnlyQuotesTheLimitBannerFinishesNormally(t *testing.T) {
	for _, footer := range []string{footer0155, footerQuota} {
		for _, kind := range []string{"cat", "plain", "bullet", "diff", "source", "source2", "panic"} {
			e := newFB(t)
			bot, run, turn := e.limitTurn("codex", quoting(kind, footer))
			if err := e.capture(bot, run, nil); err != nil {
				t.Fatal(err)
			}
			if s := e.status(turn); s != "in_flight" {
				t.Fatalf("%s／%s：掃描不動這一回合: %s", kind, footer, s)
			}
			if len(e.host.marked) != 0 {
				t.Fatalf("%s／%s：額度不標 %v", kind, footer, e.host.marked)
			}
			if !e.try(run, turn) || e.status(turn) != "completed_fallback" {
				t.Fatalf("%s／%s：備援照一般回覆收，不是撞限: %s", kind, footer, e.status(turn))
			}
			if len(e.host.marked) != 0 {
				t.Fatalf("%s／%s %v", kind, footer, e.host.marked)
			}
		}
	}
}

func TestALimitBannerFailsTheTurnMarksOnceAndWritesTheNoticeOnce(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("codex", "› Reply with PONG\n\n"+farLimit+"\n\n› \n")
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if e.status(turn) != "failed" || len(e.host.marked) != 1 || len(e.host.shadow) != 1 {
		t.Fatal(e.status(turn), e.host.marked, e.host.shadow)
	}
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if n := e.one("SELECT COUNT(*) FROM messages WHERE role='system' AND content LIKE '%hit your usage limit%'"); n != "1" {
		t.Fatal("通知只寫一次", n)
	}
	if len(e.host.marked) != 1 {
		t.Fatal("not fresh and nothing in flight: no second mark", e.host.marked)
	}
}

func TestALimitNoticeWhoseKeyIsUnknownIsOwedNotGuessed(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("codex", "› Reply with PONG\n\n"+farLimit+"\n\n› \n")
	if err := e.capture(bot, run, errors.New("quota key unknown")); err == nil {
		t.Fatal("記不進去要回錯")
	}
	if e.status(turn) != "failed" {
		t.Fatal("回合照樣收")
	}
}

func TestTheGrokLimitScreensAreMarkedAgainstTheGrokBot(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/fixtures/grok_limit_hit.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, scr := range []string{grokTicket, string(raw)} {
		e := newFB(t)
		bot, run, turn := e.limitTurn("grok", scr)
		if err := e.capture(bot, run, nil); err != nil {
			t.Fatal(err)
		}
		if len(e.host.marked) == 0 || !strings.HasPrefix(e.host.marked[0], "codex:"+bot+":") {
			t.Fatal("grok 撞限走 mark_codex_limit_hit，bot 是 grok 那顆", e.host.marked)
		}
		if e.status(turn) != "failed" {
			t.Fatal(e.status(turn))
		}
	}
}

func TestAGrokLimitWhoseKeyIsUnknownIsOwed(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("grok", grokTicket)
	if err := e.capture(bot, run, errors.New("identity table not detected")); err == nil {
		t.Fatal("記不進去回錯")
	}
	if e.status(turn) != "failed" {
		t.Fatal("回合照樣收")
	}
}

func TestAClaudeBotShowingTheSameWordsIsLeftAlone(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("claude", grokTicket)
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 {
		t.Fatal(e.status(turn), e.host.marked)
	}
}

func TestACaptureForAnOlderRunIsDropped(t *testing.T) {
	e := newFB(t)
	bot, _, turn := e.limitTurn("codex", "› Reply with PONG\n\n"+farLimit+"\n\n› \n")
	if err := e.capture(bot, "some-older-run", nil); err != nil {
		t.Fatal(err)
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 {
		t.Fatal("an old read must not land on a new run")
	}
}
