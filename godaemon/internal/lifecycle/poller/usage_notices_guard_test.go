package poller

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const resetNotice = "• You have 1 usage limit reset available. Run /usage to use it."

type faultyNoticeHost struct {
	noticeHost
	lines     *[]uint32
	paneErr   error
	noClient  bool
	readErr   error
	insertErr error
}

func (h faultyNoticeHost) FallbackPane(ctx context.Context, run db.Run) (FallbackPane, error) {
	if h.paneErr != nil {
		return nil, h.paneErr
	}
	if h.noClient {
		return nil, nil
	}
	p, _ := h.noticeHost.FallbackPane(ctx, run)
	return faultyPane{FallbackPane: p, err: h.readErr, lines: h.lines}, nil
}

func (h faultyNoticeHost) InsertSystemNotice(ctx context.Context, conv, notice string) error {
	if h.insertErr != nil {
		return h.insertErr
	}
	return h.noticeHost.InsertSystemNotice(ctx, conv, notice)
}

type faultyPane struct {
	FallbackPane
	err   error
	lines *[]uint32
}

func (p faultyPane) Read(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	if p.lines != nil {
		*p.lines = append(*p.lines, lines)
	}
	if p.err != nil {
		return ports.HerdrPaneRead{}, p.err
	}
	return p.FallbackPane.Read(ctx, pane, source, lines)
}

func (e *fbEnv) captureWith(h NoticeHost, bot, run string, race func(point, id string)) error {
	return CaptureCodexUsageNotices(e.ctx, NoticeDeps{DB: e.store, Banners: e.banners, Host: h, Race: race}, ports.BotID(bot), ports.RunID(run))
}

func (e *fbEnv) plainHost() noticeHost { return noticeHost{fbHost: e.host, e: e} }

func (e *fbEnv) rawExec(stmt string) {
	e.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+e.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		e.t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(stmt); err != nil {
		e.t.Fatal(err)
	}
}

const limitScreen = "› Reply with PONG\n\n" + farLimit + "\n\n› \n"

func TestAClaudeBotShowingACodexBannerIsLeftAlone(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("claude", limitScreen)
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 {
		t.Fatal(e.status(turn), e.host.marked)
	}
	if n := e.one("SELECT COUNT(*) FROM messages WHERE role='system'"); n != "0" {
		t.Fatal("no notice for a claude bot", n)
	}
}

func TestAReadErrorBeforeTheScreenIsReturned(t *testing.T) {
	e := newFB(t)
	bot, run, _ := e.limitTurn("codex", limitScreen)
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	if err := CaptureCodexUsageNotices(ctx, NoticeDeps{DB: e.store, Banners: e.banners, Host: e.plainHost()}, ports.BotID(bot), ports.RunID(run)); err == nil {
		t.Fatal("a failed run read must surface")
	}
}

func TestPaneProblemsAreReturnedOrSkipped(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("codex", limitScreen)
	boom := errors.New("pane gone")
	if err := e.captureWith(faultyNoticeHost{noticeHost: e.plainHost(), paneErr: boom}, bot, run, nil); !errors.Is(err, boom) {
		t.Fatalf("pane error = %v", err)
	}
	if err := e.captureWith(faultyNoticeHost{noticeHost: e.plainHost(), readErr: boom}, bot, run, nil); !errors.Is(err, boom) {
		t.Fatalf("read error = %v", err)
	}
	if err := e.captureWith(faultyNoticeHost{noticeHost: e.plainHost(), insertErr: boom}, bot, run, nil); !errors.Is(err, boom) {
		t.Fatalf("insert error = %v", err)
	}
	if len(e.host.marked) != 0 {
		t.Fatal("nothing marked on errors", e.host.marked)
	}
	e.exec("UPDATE runs SET pane_id=NULL WHERE id=?", run)
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 {
		t.Fatal("a run without a pane is skipped")
	}
}

func TestAConversationErrorIsReturned(t *testing.T) {
	e := newFB(t)
	bot, run, _ := e.limitTurn("codex", limitScreen)
	e.exec("DELETE FROM turns WHERE conversation_id=?", e.conv(bot))
	e.exec("DELETE FROM conversations WHERE bot_id=?", bot)
	e.rawExec("CREATE TRIGGER noconv BEFORE INSERT ON conversations BEGIN SELECT RAISE(ABORT, 'boom'); END")
	if err := e.capture(bot, run, nil); err == nil {
		t.Fatal("a conversation that cannot be created must surface")
	}
}

func TestABannerAlreadyOnScreenBeforeTheTurnIsHistory(t *testing.T) {
	e := newFB(t)
	bot := e.bot("cx", "codex")
	run := e.fakeRun(bot)
	e.setScreen(bot, limitScreen)
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	turn := e.aTurn(bot, run, "in_flight")
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 {
		t.Fatal("an old banner is not a limit hit", e.status(turn), e.host.marked)
	}
	if n := e.one("SELECT COUNT(*) FROM messages WHERE role='system'"); n != "0" {
		t.Fatal("history is not written as a notice", n)
	}
}

func TestHeadroomOnTheStatusLineMakesABannerHistory(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("codex", "› Reply with PONG\n\n"+farLimit+"\n\n› \n\n"+footerQuota+"\n")
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 {
		t.Fatal("headroom says the banner is old", e.status(turn), e.host.marked)
	}
}

func TestANonLimitNoticeIsWrittenButNeverMarks(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("codex", "› hi\n\n"+resetNotice+"\n\n› \n")
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if n := e.one("SELECT COUNT(*) FROM messages WHERE role='system' AND content LIKE '%usage limit reset%'"); n != "1" {
		t.Fatal("the notice is written", n)
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 || len(e.host.shadow) != 0 {
		t.Fatal("a reset notice is not a limit hit", e.status(turn), e.host.marked)
	}
}

func TestAKnownNoticeWithNothingInFlightIsNotMarkedAgain(t *testing.T) {
	e := newFB(t)
	bot := e.bot("cx", "codex")
	run := e.fakeRun(bot)
	e.setScreen(bot, limitScreen)
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	notices := screen.CodexUsageNoticeLines(limitScreen)
	if len(notices) != 1 {
		t.Fatal(notices)
	}
	e.insertMessage(e.conv(bot), nil, "system", notices[0], "system")
	e.setScreen(bot, "› a\n\n"+farLimit+"\n\n› b\n\n"+farLimit+"\n\n› \n")
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if len(e.host.marked) != 0 {
		t.Fatal("not fresh and nothing in flight: not marked", e.host.marked)
	}
}

func TestAFailedTurnIsAnnouncedOnlyWhenTheFailApplied(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("codex", limitScreen)
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.host.turns, []ports.TurnID{ports.TurnID(turn)}) {
		t.Fatal("the failed turn is announced once", e.host.turns)
	}

	e2 := newFB(t)
	bot2, run2, turn2 := e2.limitTurn("codex", limitScreen)
	race := func(point, _ string) {
		if point == "codex_notice_after_insert" {
			e2.exec("UPDATE turns SET status='completed' WHERE id=?", turn2)
		}
	}
	if err := e2.captureWith(e2.plainHost(), bot2, run2, race); err != nil {
		t.Fatal(err)
	}
	if e2.status(turn2) != "completed" || len(e2.host.turns) != 0 {
		t.Fatal("a turn that ended in the meantime is not failed or announced", e2.status(turn2), e2.host.turns)
	}
}

func TestAFailWriteErrorIsReturned(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("codex", limitScreen)
	e.rawExec("CREATE TRIGGER nofail BEFORE UPDATE OF status ON turns BEGIN SELECT RAISE(ABORT, 'boom'); END")
	if err := e.capture(bot, run, nil); err == nil {
		t.Fatal("a failed turn write must surface")
	}
	if e.status(turn) != "in_flight" || len(e.host.turns) != 0 {
		t.Fatal(e.status(turn), e.host.turns)
	}
}

func TestANewBannerWithNothingInFlightIsStillMarkedOnce(t *testing.T) {
	e := newFB(t)
	bot := e.bot("cx", "codex")
	run := e.fakeRun(bot)
	e.setScreen(bot, limitScreen)
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if len(e.host.marked) != 0 {
		t.Fatal("the first read with nothing in flight is history", e.host.marked)
	}
	e.setScreen(bot, "› a\n\n"+farLimit+"\n\n› b\n\n"+farLimit+"\n\n› \n")
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if len(e.host.marked) != 1 || len(e.host.shadow) != 1 {
		t.Fatal("a new limit notice marks the account even with no turn in flight", e.host.marked, e.host.shadow)
	}
}

func TestTheCaptureReadsTheLast200UnwrappedLines(t *testing.T) {
	e := newFB(t)
	bot, run, _ := e.limitTurn("codex", limitScreen)
	var lines []uint32
	if err := e.captureWith(faultyNoticeHost{noticeHost: e.plainHost(), lines: &lines}, bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(lines, []uint32{200}) {
		t.Fatalf("lines = %v", lines)
	}
}

func TestARunWithoutAHerdrClientIsSkippedQuietly(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("codex", limitScreen)
	if err := e.captureWith(faultyNoticeHost{noticeHost: e.plainHost(), noClient: true}, bot, run, nil); err != nil {
		t.Fatalf("no Herdr client for this run is not an error: %v", err)
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 || len(e.host.shadow) != 0 {
		t.Fatal("no client: nothing marked", e.status(turn), e.host.marked, e.host.shadow)
	}
	if n := e.one("SELECT COUNT(*) FROM messages WHERE role='system'"); n != "0" {
		t.Fatal("no client: no notice", n)
	}
}

func TestAnInFlightReadErrorKeepsTheFirstSightingForTheRetry(t *testing.T) {
	e := newFB(t)
	bot, run, turn := e.limitTurn("codex", limitScreen)
	e.rawExec("UPDATE turns SET resend_count='not-a-number' WHERE id='" + turn + "'")
	if err := e.capture(bot, run, nil); err == nil {
		t.Fatal("a turn that cannot be scanned must surface")
	}
	if n := e.one("SELECT COUNT(*) FROM messages WHERE role='system'"); n != "0" || len(e.host.marked) != 0 {
		t.Fatal("nothing written or marked before the turn is read", n, e.host.marked)
	}
	e.exec("UPDATE turns SET resend_count=0 WHERE id=?", turn)
	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	if e.status(turn) != "failed" || len(e.host.marked) != 1 {
		t.Fatal("the retry on the same screen still closes the turn", e.status(turn), e.host.marked)
	}
}

func TestTryFallbackWithoutAHerdrClientIsAnError(t *testing.T) {
	e := newFB(t)
	_, run, turn := e.limitTurn("codex", limitScreen)
	e.host.noClient = true
	tid := ports.TurnID(turn)
	ok, err := e.fb.TryFallback(e.ctx, ports.RunID(run), &tid)
	if ok || err == nil || err.Error() != "no Herdr session is available for run `"+run+"`" {
		t.Fatalf("no client = %v %v", ok, err)
	}
	if e.status(turn) != "in_flight" || len(e.host.marked) != 0 {
		t.Fatal("nothing settled without a client", e.status(turn), e.host.marked)
	}
}
