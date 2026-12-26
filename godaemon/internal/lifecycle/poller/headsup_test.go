package poller

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const headsUp5h = "⚠ Heads up, you have less than 10% of your 5h limit left. Run /status for a breakdown."

func TestAHeadsUpIsRecordedOncePerWindowAndNeverAsALimitHit(t *testing.T) {
	e := newFB(t)
	wrapped := "⚠ Heads up, you have less than 10% of your 5h limit left. Run /status for a\n  breakdown."
	idle := func(rows string) string { return rows + "\n\n› \n\n" + footerQuota }
	bot, run, turn := e.limitTurn("codex", idle(wrapped))
	rows := &HeadsUpRows{}
	now := time.Now()
	capture := func() {
		t.Helper()
		d := NoticeDeps{DB: e.store, Banners: e.banners, Host: noticeHost{fbHost: e.host, e: e}, HeadsUp: rows, Now: func() time.Time { return now }}
		if err := CaptureCodexUsageNotices(e.ctx, d, ports.BotID(bot), ports.RunID(run)); err != nil {
			t.Fatal(err)
		}
	}
	count := func() string {
		return e.one("SELECT COUNT(*) FROM messages WHERE role='system' AND content='" + headsUp5h + "'")
	}
	capture()
	capture()
	if count() != "1" {
		t.Fatal("recorded", count())
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 {
		t.Fatal("a heads-up is no limit hit", e.status(turn), e.host.marked)
	}
	now = now.Add(6 * time.Hour)
	capture()
	if count() != "1" {
		t.Fatal("the row left on screen is not a new warning", count())
	}
	e.setScreen(bot, idle(wrapped+"\n\n• ok\n\n"+headsUp5h))
	capture()
	if count() != "2" {
		t.Fatal("the next window's warning is recorded", count())
	}
}

func TestAQuotedHeadsUpIsNotRecorded(t *testing.T) {
	for _, screen := range []string{
		"• " + headsUp5h + "\n\n› \n\n" + footerQuota,
		"• It said:\n  " + headsUp5h + "\n\n› \n\n" + footerQuota,
		"› what does this mean\n  " + headsUp5h + "\n\n• no idea\n\n› \n\n" + footerQuota,
	} {
		e := newFB(t)
		bot, run, _ := e.limitTurn("codex", screen)
		if err := e.capture(bot, run, nil); err != nil {
			t.Fatal(err)
		}
		if n := e.one("SELECT COUNT(*) FROM messages WHERE role='system'"); n != "0" {
			t.Fatal(screen, n)
		}
	}
}

func TestAPageWarningIsNotRewrittenByARestartForAWeek(t *testing.T) {
	e := newFB(t)
	bot := e.bot("cx", "codex")
	const deprecation = "`x` is deprecated."
	heads := headsUp5h[len("⚠ "):]
	now := time.Now()
	record := func(startedAt time.Time) {
		t.Helper()
		d := NoticeDeps{DB: e.store, Banners: e.banners, Host: noticeHost{fbHost: e.host, e: e}, Now: func() time.Time { return now }}
		run := db.Run{ID: "r", BotID: bot, StartedAt: startedAt.UTC().Format("2006-01-02T15:04:05.000Z")}
		if err := RecordCodexWarnings(e.ctx, d, db.Bot{ID: bot, Name: "cx", Kind: "codex"}, run, []string{deprecation, heads}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(content string) string {
		return e.one("SELECT COUNT(*) FROM messages WHERE role='system' AND content='" + content + "'")
	}
	record(now.Add(-time.Hour))
	record(now.Add(time.Hour))
	if count("⚠ "+deprecation) != "1" || count(headsUp5h) != "2" {
		t.Fatal("after a restart", count("⚠ "+deprecation), count(headsUp5h))
	}
	now = now.Add(8 * 24 * time.Hour)
	record(now)
	if count("⚠ "+deprecation) != "2" {
		t.Fatal("a week later it is news again", count("⚠ "+deprecation))
	}
}
