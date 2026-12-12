package unsentdraft

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stuckturns"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type guardPane struct {
	*fakePane
	sendErr error
	panes   []string
}

func (p *guardPane) SendKeys(ctx context.Context, pane string, keys []string) error {
	p.panes = append(p.panes, pane)
	if p.sendErr != nil {
		return p.sendErr
	}
	return p.fakePane.SendKeys(ctx, pane, keys)
}

type guardHost struct {
	*fakeHost
	client     Client
	clientErr  error
	notCurrent bool
	onDismiss  func()
	emits      int
}

func (h *guardHost) ClientFor(context.Context, db.Run) (Client, error) {
	if h.clientErr != nil {
		return nil, h.clientErr
	}
	return h.client, nil
}

func (h *guardHost) RunIfCurrent(ctx context.Context, f ports.HostFence, fn func(context.Context) error) (bool, error) {
	if h.notCurrent {
		return false, nil
	}
	return true, fn(ctx)
}

func (h *guardHost) DismissCodexCompletion(context.Context, Client, string, string, string, string) (bool, error) {
	if h.onDismiss != nil {
		h.onDismiss()
	}
	return true, nil
}

func (h *guardHost) Emit(context.Context, string, map[string]any) { h.emits++ }

func guardFixture(t *testing.T, comp []string) (*fixture, *guardHost, *guardPane) {
	f := newFixture(t, comp, false)
	p := &guardPane{fakePane: f.pane}
	h := &guardHost{fakeHost: f.host, client: p}
	f.c.d.Host = h
	return f, h, p
}

func failTurnUpdates(f *fixture, column string) {
	f.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+f.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		f.t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("CREATE TRIGGER boom BEFORE UPDATE OF " + column + " ON turns BEGIN SELECT RAISE(ABORT, 'boom'); END"); err != nil {
		f.t.Fatal(err)
	}
}

type shapeCounter struct {
	mu sync.Mutex
	n  int
}

func (c *shapeCounter) Enabled(context.Context, slog.Level) bool { return true }
func (c *shapeCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "composer shape at the stuck-turn check" {
		c.mu.Lock()
		c.n++
		c.mu.Unlock()
	}
	return nil
}
func (c *shapeCounter) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *shapeCounter) WithGroup(string) slog.Handler      { return c }

func TestTheUnreadableTableAlwaysEvictsTheOldestEntry(t *testing.T) {
	for trial := range 20 {
		u := unreadable{rounds: map[string]roundEntry{}}
		for i := range 32 {
			u.again(fmt.Sprintf("t%d", i), 32)
		}
		u.again("new", 32)
		if _, ok := u.rounds["t0"]; ok {
			t.Fatalf("trial %d: the oldest entry must go first", trial)
		}
		if len(u.rounds) != 32 {
			t.Fatalf("trial %d: len %d", trial, len(u.rounds))
		}
	}
}

func TestAnEchoErrorIsReturnedAndAnEmptyEchoReadsNothing(t *testing.T) {
	f, _, _ := guardFixture(t, []string{"someone else's words"})
	boom := errors.New("echo failed")
	f.c.d.Echo = func(context.Context, ports.TurnID) ([]string, error) { return nil, boom }
	if rec, err := f.c.BeforeIdleClose(f.ctx, f.run(), f.turn()); !errors.Is(err, boom) || rec != stuckturns.Proceed {
		t.Fatalf("echo error = %v %v", rec, err)
	}
	f.c.d.Echo = func(context.Context, ports.TurnID) ([]string, error) { return nil, nil }
	want(t, f.check(), stuckturns.Proceed, "nothing was typed")
	want(t, f.pane.reads, 0, "no prompt text: the screen is not read")
	want(t, len(f.alerts()), 0, "alerts")
}

func TestABotReadErrorIsReturned(t *testing.T) {
	f, _, _ := guardFixture(t, []string{prompt})
	f.c.d.Echo = func(context.Context, ports.TurnID) ([]string, error) { return []string{prompt}, nil }
	run, tr := f.run(), f.turn()
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if rec, err := f.c.BeforeIdleClose(ctx, run, tr); err == nil || rec != stuckturns.Proceed {
		t.Fatalf("bot read error = %v %v", rec, err)
	}
	want(t, f.pane.reads, 0, "reads")
}

func TestAPIAndMissingBotsAreClosedWithoutReadingTheScreen(t *testing.T) {
	f, _, _ := guardFixture(t, []string{prompt})
	f.exec("UPDATE bots SET kind=? WHERE id='b'", kinds.ClaudeAPI)
	want(t, f.check(), stuckturns.Proceed, "api bot")
	want(t, f.pane.reads, 0, "api bots have no composer")
	f.exec("UPDATE bots SET kind='codex' WHERE id='b'")
	run := f.run()
	run.BotID = "nobody"
	if rec, err := f.c.BeforeIdleClose(f.ctx, run, f.turn()); err != nil || rec != stuckturns.Proceed {
		t.Fatalf("missing bot = %v %v", rec, err)
	}
	want(t, f.pane.reads, 0, "missing bot")
}

func TestReadScreenRefusesAPaneLessRunAndAClientError(t *testing.T) {
	f, h, _ := guardFixture(t, []string{prompt})
	run := f.run()
	run.PaneID = nil
	if _, err := f.c.ReadScreen(f.ctx, run); err == nil {
		t.Fatal("a run without a pane cannot be read")
	}
	h.clientErr = errors.New("no client")
	if _, err := f.c.ReadScreen(f.ctx, f.run()); !errors.Is(err, h.clientErr) {
		t.Fatalf("client error = %v", err)
	}
}

func TestAnAlertIsAnnouncedOnlyWhenItIsNew(t *testing.T) {
	f, h, _ := guardFixture(t, []string{"請照 #1872 的裁示把 CI 的快取鍵改成別的名字"})
	f.check()
	want(t, h.emits, 1, "first alert announced")
	f.check()
	want(t, h.emits, 1, "the same key is not announced again")
}

func TestTheShapeReportsNoneForMissingParts(t *testing.T) {
	cases := []struct{ screen, want string }{
		{"", "rows=0 "},
		{"plain\n", "folded_chars=none"},
		{"[Pasted Content 12\n", "folded_chars=none"},
		{"[Pasted Content 12 lines]\n", "folded_chars=none"},
		{"no glyph here\n", "glyph_row=none from_bottom=none glyph_in_tail=false edge_col=none"},
		{"› typed\n", "edge_col=none"},
		{"› ab │\n│ x\nplain\n", "glyph_row=0 from_bottom=3 glyph_in_tail=true edge_col=5 edge_rows_in_tail=2"},
		{"row\n› last\n", "glyph_row=1 from_bottom=1"},
		{"[Pasted Content 10 chars]\n", "folded_chars=10 "},
		{"[Pasted Content +5 chars]\n", "folded_chars=none"},
	}
	for _, c := range cases {
		if got := boxShape("codex", c.screen, "s", composer.BoxNonEmpty); !strings.Contains(got, c.want) {
			t.Errorf("%q: %s (want %s)", c.screen, got, c.want)
		}
	}
	tall := "› top\n" + strings.Repeat("row\n", composerTail+5)
	if got := boxShape("codex", tall, "s", composer.BoxNonEmpty); !strings.Contains(got, "glyph_row=0 ") || !strings.Contains(got, "glyph_in_tail=false") {
		t.Errorf("a glyph above the tail: %s", got)
	}
}

func TestTheShapeIsLoggedOncePerEpisodeAndTheTableIsBounded(t *testing.T) {
	c := &shapeCounter{}
	prev := slog.Default()
	slog.SetDefault(slog.New(c))
	defer slog.SetDefault(prev)
	ch := New(Deps{})
	ch.diagnoseBoxOnce("e0", "codex", "› x\n", "x", composer.BoxNonEmpty)
	ch.diagnoseBoxOnce("e0", "codex", "› x\n", "x", composer.BoxNonEmpty)
	want(t, c.n, 1, "once per episode")
	for i := 1; i < diagnosedMax; i++ {
		ch.diagnoseBoxOnce(fmt.Sprintf("e%d", i), "codex", "› x\n", "x", composer.BoxNonEmpty)
	}
	want(t, c.n, diagnosedMax, "each new episode once")
	want(t, len(ch.diagnosed), diagnosedMax, "table full")
	ch.diagnoseBoxOnce("e1", "codex", "› x\n", "x", composer.BoxNonEmpty)
	want(t, c.n, diagnosedMax+1, "a full table is cleared, so an old episode logs again")
	want(t, len(ch.diagnosed), 1, "cleared")
}

func TestAResendClaimErrorIsReturnedWithoutFailingTheTurn(t *testing.T) {
	f, _, _ := guardFixture(t, []string{prompt})
	failTurnUpdates(f, "resend_count")
	if rec, err := f.c.BeforeIdleClose(f.ctx, f.run(), f.turn()); err == nil || rec != stuckturns.Proceed {
		t.Fatalf("claim error = %v %v", rec, err)
	}
	if _, err := f.c.claimResend(f.ctx, "t"); err == nil {
		t.Fatal("claim error must surface")
	}
	want(t, f.turn().Status, "in_flight", "status")
	want(t, f.pane.enters(), 0, "enters")
}

func TestTheEnterGoesToTheRunsPane(t *testing.T) {
	f, _, p := guardFixture(t, []string{prompt})
	want(t, f.check(), stuckturns.Wait, "wait")
	if len(p.panes) != 1 || p.panes[0] != "pane-b" {
		t.Fatalf("keys went to %v", p.panes)
	}
}

func TestTheRunIsRecheckedBeforeAndAfterDismissingACompletion(t *testing.T) {
	f, h, _ := guardFixture(t, []string{prompt})
	run, tr := f.run(), f.turn()
	if ok, err := f.c.claimResend(f.ctx, "t"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	f.exec("UPDATE runs SET pane_id='pane-moved' WHERE id='r'")
	h.onDismiss = func() { f.exec("UPDATE runs SET pane_id='pane-b' WHERE id='r'") }
	if rec, err := f.c.PressEnterOnce(f.ctx, run, "codex", tr, []string{prompt}); err != nil || rec != stuckturns.Wait {
		t.Fatal(rec, err)
	}
	want(t, f.pane.enters(), 0, "a run that changed before the first check is not pressed")

	f.exec("UPDATE runs SET pane_id='pane-b' WHERE id='r'")
	h.onDismiss = func() { f.exec("UPDATE runs SET agent_status='working' WHERE id='r'") }
	if ok, err := f.c.claimResend(f.ctx, "t"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if rec, err := f.c.PressEnterOnce(f.ctx, run, "codex", tr, []string{prompt}); err != nil || rec != stuckturns.Wait {
		t.Fatal(rec, err)
	}
	want(t, f.pane.enters(), 0, "codex is checked again after the completion is dismissed")
	want(t, f.resends(), "0", "refunded")
}

func TestAFailedKeyOrAStaleFenceDoesNotCountAsPressed(t *testing.T) {
	f, h, p := guardFixture(t, []string{prompt})
	p.sendErr = errors.New("send refused")
	want(t, f.check(), stuckturns.Wait, "wait")
	want(t, len(f.host.observed), 0, "a failed key is not working")
	want(t, f.resends(), "1", "an error keeps the claim")

	f.exec("UPDATE turns SET resend_count=0 WHERE id='t'")
	p.sendErr = nil
	h.notCurrent = true
	want(t, f.check(), stuckturns.Wait, "wait")
	want(t, len(f.host.observed), 0, "a stale fence presses nothing")
	want(t, f.pane.enters(), 0, "enters")
	want(t, f.resends(), "0", "a stale fence refunds the claim")
}

func TestARefundErrorIsReturned(t *testing.T) {
	f, h, _ := guardFixture(t, []string{prompt})
	run, tr := f.run(), f.turn()
	if ok, err := f.c.claimResend(f.ctx, "t"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	h.notCurrent = true
	failTurnUpdates(f, "resend_count")
	if rec, err := f.c.PressEnterOnce(f.ctx, run, "codex", tr, []string{prompt}); err == nil || rec != stuckturns.Wait {
		t.Fatalf("refund error = %v %v", rec, err)
	}
}

func TestStillTheSameChecksEveryField(t *testing.T) {
	f, _, _ := guardFixture(t, []string{prompt})
	run, tr := f.run(), f.turn()
	same := func(msg string, w bool) {
		t.Helper()
		got, err := f.c.stillTheSame(f.ctx, run, tr)
		if err != nil || got != w {
			t.Fatalf("%s: %v %v", msg, got, err)
		}
	}
	same("unchanged", true)
	f.exec("UPDATE runs SET state='exited' WHERE id='r'")
	same("state", false)
	f.exec("UPDATE runs SET state='running', herdr_session='other' WHERE id='r'")
	same("session", false)
	f.exec("UPDATE runs SET herdr_session='test' WHERE id='r'")
	f.exec("UPDATE turns SET delivery='ok' WHERE id='t'")
	same("delivery proven", false)
	f.exec("UPDATE turns SET delivery='unknown' WHERE id='t'")
	other := tr
	other.ID = "other"
	if got, err := f.c.stillTheSame(f.ctx, run, other); err != nil || got {
		t.Fatalf("another turn: %v %v", got, err)
	}
	gone := run
	gone.ID = "gone"
	if got, err := f.c.stillTheSame(f.ctx, gone, tr); err != nil || got {
		t.Fatalf("a missing run: %v %v", got, err)
	}
	same("restored", true)
	f.exec("UPDATE turns SET status='completed' WHERE id='t'")
	same("no turn in flight", false)
}

func TestSameStrTreatsNilAsItsOwnValue(t *testing.T) {
	a, b, c := "x", "x", "y"
	for _, k := range []struct {
		l, r *string
		w    bool
	}{{nil, nil, true}, {nil, &a, false}, {&a, nil, false}, {&a, &b, true}, {&a, &c, false}} {
		want(t, sameStr(k.l, k.r), k.w, fmt.Sprintf("%v %v", k.l, k.r))
	}
}

func TestFailingATurnThatAlreadyEndedChangesNothing(t *testing.T) {
	f, h, _ := guardFixture(t, []string{prompt})
	f.exec("UPDATE turns SET status='completed' WHERE id='t'")
	rec, err := f.c.failUndelivered(f.ctx, f.run(), db.Bot{ID: "b", Name: "a-ci"}, f.turn(), []string{prompt})
	if err != nil || rec != stuckturns.Wait {
		t.Fatal(rec, err)
	}
	want(t, len(f.alerts()), 0, "no alert")
	want(t, h.emits, 0, "no announcement")
	want(t, len(f.host.turns), 0, "no turn event")
	want(t, f.strs("SELECT COUNT(*) FROM messages WHERE role='system'")[0], "0", "no note")
}

func TestAFailWriteErrorIsReturned(t *testing.T) {
	f, _, _ := guardFixture(t, []string{prompt})
	failTurnUpdates(f, "status")
	rec, err := f.c.failUndelivered(f.ctx, f.run(), db.Bot{ID: "b", Name: "a-ci"}, f.turn(), []string{prompt})
	if err == nil || rec != stuckturns.Proceed {
		t.Fatalf("fail write error = %v %v", rec, err)
	}
	want(t, len(f.alerts()), 0, "no alert")
}
