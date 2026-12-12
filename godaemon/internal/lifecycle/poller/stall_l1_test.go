package poller

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const (
	l1Prompt = "think more if can be even faster"
	l1Rule   = "─────────────────────────────────────────────────────────────────────────────"
	l1Busy   = "✽ Orchestrating… (13s · ↓ 537 tokens · thinking with high effort)\n  ⎿ Tip: Run /install-github-app\n" + l1Rule + "\n❯\n" + l1Rule + "\n"
	l1Idle   = l1Rule + "\n❯\n" + l1Rule + "\n"
)

func l1Box(row string) string {
	return "⏺ 先前的回覆\n\n✻ Worked for 2s · done 3:34 PM\n" + l1Rule + "\n" + row + "\n" + l1Rule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
}

type l1Clock struct {
	*portstest.FakeClock
	t      *testing.T
	mu     sync.Mutex
	slept  []time.Duration
	during func(n int, d time.Duration)
}

func (c *l1Clock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.slept = append(c.slept, d)
	n := len(c.slept)
	c.mu.Unlock()
	if n > 40 {
		c.t.Errorf("the watchdog never settled: %v", c.slept[:12])
		return errors.New("runaway watchdog")
	}
	c.FakeClock.Advance(d)
	if c.during != nil {
		c.during(n, d)
	}
	return ctx.Err()
}

type l1Tasks struct{}

func (l1Tasks) PortMode() ports.Mode { return ports.ModeReplay }

func (l1Tasks) Go(ctx context.Context, _ string, fn func(context.Context)) { fn(ctx) }

func (l1Tasks) Wait() {}

type l1Host struct {
	mu        sync.Mutex
	screen    string
	styled    *string
	readErr   error
	onRead    func()
	keys      [][]string
	typed     []string
	answers   []func() (Redelivered, error)
	mayType   error
	hook      bool
	dismissed func() (bool, error)
	events    []string
	late      []string
}

func (h *l1Host) StallClient(context.Context, db.Run) (StallClient, error) { return h, nil }

func (h *l1Host) MayType(string) error { return h.mayType }

func (h *l1Host) HasHookActivity(context.Context, ports.BotID, string, ports.TurnID) bool {
	return h.hook
}

func (h *l1Host) ArmLateProof(run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	h.late = append(h.late, strings.Join([]string{run, bot, turn}, "/"))
}

func (h *l1Host) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	h.events = append(h.events, "message_added:"+m.Role)
}

func (h *l1Host) EmitTurn(_ context.Context, turn ports.TurnID) {
	h.events = append(h.events, "turn_updated:"+turn)
}

func (h *l1Host) Read(context.Context, string, string, uint32) (string, error) {
	if h.onRead != nil {
		h.onRead()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.screen, h.readErr
}

func (h *l1Host) ReadStyled(context.Context, string, string, uint32) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.styled != nil {
		return *h.styled, h.readErr
	}
	return h.screen, h.readErr
}

func (h *l1Host) SendKeys(_ context.Context, pane string, keys []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.keys = append(h.keys, append([]string{pane}, keys...))
	return nil
}

func (h *l1Host) DismissCodexCompletion(context.Context, string, string, string, string) (bool, error) {
	if h.dismissed != nil {
		return h.dismissed()
	}
	return true, nil
}

func (h *l1Host) Redeliver(_ context.Context, _ db.Run, _ db.Bot, text string) (Redelivered, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.answers) > 0 {
		next := h.answers[0]
		h.answers = h.answers[1:]
		out, err := next()
		if err != nil || out.Kind != RedeliveredNotAttempted {
			h.typed = append(h.typed, text)
		}
		return out, err
	}
	h.typed = append(h.typed, text)
	return Redelivered{Kind: RedeliveredSent}, nil
}

type l1Env struct {
	*fbEnv
	host           *l1Host
	clock          *l1Clock
	gens           *appstate.TimerGens
	w              *StallWatch
	bot, run, turn string
}

func l1New(t *testing.T, kind, screen string) *l1Env {
	t.Helper()
	e := &l1Env{fbEnv: newFB(t), host: &l1Host{screen: screen}, gens: appstate.NewTimerGens()}
	e.clock = &l1Clock{FakeClock: portstest.NewFakeClock(time.Now().UnixMilli()), t: t}
	e.bot = e.fbEnv.bot("l1", kind)
	e.run, e.turn = e.inFlight(e.bot)
	e.exec("UPDATE turns SET prompt_text=? WHERE id=?", l1Prompt, e.turn)
	e.insertMessage(e.conv(e.bot), &e.turn, "user", l1Prompt, "web")
	e.setScreen(e.bot, screen)
	e.w = NewStallWatch(StallDeps{DB: e.store, Clock: e.clock, Locks: appstate.NewBotLocks(), Tasks: l1Tasks{}, Gens: e.gens,
		State: StoreState{Store: e.store}, Parser: claude.Parser{}, Fallback: e.fb, Host: e.host})
	return e
}

func (e *l1Env) watch() { e.w.ArmStall(e.ctx, e.run, e.bot, e.turn) }

func (e *l1Env) state(sent ...string) *stallState {
	return &stallState{run: e.run, bot: e.bot, turn: e.turn, gen: e.gens.Arm(e.run), deadline: StallSecs, sent: sent, sentKnown: len(sent) > 0}
}

func (e *l1Env) budget() string {
	return e.one("SELECT resend_count FROM turns WHERE id=?", e.turn)
}

func (e *l1Env) outcome() string {
	return e.one("SELECT status||'/'||delivery FROM turns WHERE id=?", e.turn)
}

func (e *l1Env) notes() []string {
	return e.strings("SELECT content FROM messages WHERE turn_id=? AND role='system'", e.turn)
}

func (e *l1Env) raw() *sql.DB {
	e.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	e.t.Cleanup(func() { raw.Close() })
	return raw
}

func (e *l1Env) ddl(statements ...string) {
	e.t.Helper()
	raw := e.raw()
	for _, s := range append([]string{"PRAGMA busy_timeout=5000", "PRAGMA foreign_keys=OFF", "PRAGMA legacy_alter_table=ON"}, statements...) {
		if _, err := raw.Exec(s); err != nil {
			e.t.Fatalf("%s: %v", s, err)
		}
	}
}

func (e *l1Env) wantUntouched(when string) {
	e.t.Helper()
	if len(e.host.typed) != 0 || len(e.host.keys) != 0 {
		e.t.Fatalf("%s: typed %q, pressed %v; want neither", when, e.host.typed, e.host.keys)
	}
}

func TestALostPromptIsReDeliveredExactlyOnceThenTheTurnFails(t *testing.T) {
	e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
	e.watch()
	if !slices.Equal(e.host.typed, []string{l1Prompt}) {
		t.Fatalf("typed %q, want the prompt once", e.host.typed)
	}
	eq(t, e.budget(), "1", "resend budget")
	eq(t, e.outcome(), "failed/ok", "turn")
	notes := e.notes()
	if len(notes) != 1 || !strings.Contains(notes[0], "已自動重送 1 次，仍沒有反應") {
		t.Fatalf("notes: %q", notes)
	}
	if want := []time.Duration{3 * time.Second, 9 * time.Second, 8 * time.Second}; !slices.Equal(e.clock.slept, want) {
		t.Fatalf("waits %v, want %v", e.clock.slept, want)
	}
	if want := []string{"message_added:system", "turn_updated:" + e.turn}; !slices.Equal(e.host.events, want) {
		t.Fatalf("events %v, want %v", e.host.events, want)
	}
	if _, armed := e.gens.Current(e.run); armed {
		t.Fatal("the settled watchdog left its timer behind")
	}
}

func TestASpentResendBudgetIsNotTypedAgainByALaterWatchdog(t *testing.T) {
	e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
	e.exec("UPDATE turns SET resend_count=1 WHERE id=?", e.turn)
	e.watch()
	e.wantUntouched("budget already spent")
	eq(t, e.budget(), "1", "resend budget")
	eq(t, e.outcome(), "failed/ok", "turn")
}

func TestTwoConcurrentResendsTypeThePromptExactlyOnce(t *testing.T) {
	e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
	var both sync.WaitGroup
	both.Add(2)
	e.host.onRead = func() { both.Done(); both.Wait() }
	out := make(chan resendResult, 2)
	for range 2 {
		st := e.state(l1Prompt)
		go func() { out <- e.w.resendLocked(e.ctx, st) }()
	}
	kinds := []resendKind{(<-out).kind, (<-out).kind}
	slices.Sort(kinds)
	if !slices.Equal(kinds, []resendKind{resendSkipped, resendSent}) {
		t.Fatalf("outcomes %v, want one skipped and one sent", kinds)
	}
	if len(e.host.typed) != 1 {
		t.Fatalf("typed %d times", len(e.host.typed))
	}
	eq(t, e.budget(), "1", "resend budget")
}

func TestNothingIsReDeliveredWhenTheRunTheTurnOrTheScreenDoesNotMatch(t *testing.T) {
	lost := fx(t, "effort_max_lost.txt")
	for name, change := range map[string]func(e *l1Env){
		"agent working":          func(e *l1Env) { e.exec("UPDATE runs SET agent_status='working' WHERE id=?", e.run) },
		"agent blocked":          func(e *l1Env) { e.exec("UPDATE runs SET agent_status='blocked' WHERE id=?", e.run) },
		"run without a pane":     func(e *l1Env) { e.exec("UPDATE runs SET pane_id=NULL WHERE id=?", e.run) },
		"marked no auto resend":  func(e *l1Env) { e.exec("UPDATE turns SET auto_resend=0, delivery_verified=0 WHERE id=?", e.turn) },
		"delivery already known": func(e *l1Env) { e.exec("UPDATE turns SET delivery='unknown' WHERE id=?", e.turn) },
		"turn already closed": func(e *l1Env) {
			e.exec("UPDATE turns SET status='completed', completed_at=? WHERE id=?", db.Now(), e.turn)
		},
		"another turn in flight": func(e *l1Env) {
			e.exec("UPDATE turns SET status='completed', completed_at=? WHERE id=?", db.Now(), e.turn)
			e.aTurn(e.bot, e.run, "in_flight")
		},
		"prompt echoed on screen": func(e *l1Env) {
			e.host.screen = strings.Replace(lost, "615330 tokens", "615330 tokens\n  ❯ "+l1Prompt, 1)
		},
		"someone's draft in the box": func(e *l1Env) { e.host.screen = strings.Replace(lost, "\n❯\n", "\n❯ 我自己的草稿\n", 1) },
		"screen unreadable":          func(e *l1Env) { e.host.readErr = errors.New("pane.read refused") },
	} {
		t.Run(name, func(t *testing.T) {
			e := l1New(t, "claude", lost)
			change(e)
			if got := e.w.resendLocked(e.ctx, e.state(l1Prompt)); got.kind != resendSkipped {
				t.Fatalf("outcome %+v, want skipped", got)
			}
			e.wantUntouched(name)
			eq(t, e.budget(), "0", "resend budget")
		})
	}
}

func TestAReplacedOrCancelledWatchdogTouchesNothing(t *testing.T) {
	for name, stop := range map[string]func(e *l1Env){
		"replaced":  func(e *l1Env) { e.gens.Arm(e.run) },
		"cancelled": func(e *l1Env) { e.w.CancelStall(e.ctx, e.run) },
	} {
		for at, when := range map[int]string{1: "before the early look", 2: "before the deadline"} {
			t.Run(name+" "+when, func(t *testing.T) {
				e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
				e.clock.during = func(n int, _ time.Duration) {
					if n == at {
						stop(e)
					}
				}
				e.watch()
				e.wantUntouched(name)
				eq(t, e.outcome(), "in_flight/ok", "turn")
				eq(t, len(e.clock.slept), at, "waits")
			})
		}
	}
}

func TestAWatchdogReplacedAfterItsResendLeavesTheTurnToItsSuccessor(t *testing.T) {
	e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
	e.clock.during = func(n int, _ time.Duration) {
		if n == 3 {
			e.gens.Arm(e.run)
		}
	}
	e.watch()
	eq(t, len(e.host.typed), 1, "typed")
	eq(t, e.outcome(), "in_flight/ok", "turn")
	if _, armed := e.gens.Current(e.run); !armed {
		t.Fatal("the successor's timer was removed")
	}
}

func TestAResendBlockedBeforeTypingIsRetriedWithTheRefundedBudget(t *testing.T) {
	e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
	e.host.answers = []func() (Redelivered, error){func() (Redelivered, error) {
		return Redelivered{Kind: RedeliveredNotAttempted, Reason: "composer_not_empty", Retry: true}, nil
	}}
	st := e.state(l1Prompt)
	e.clock.during = func(int, time.Duration) { eq(t, e.budget(), "0", "budget given back before the retry") }
	last, current := e.w.resendWithRetry(e.ctx, st)
	if !current || last.kind != resendSent || st.blocked != nil {
		t.Fatalf("outcome %+v current=%v blocked=%v", last, current, st.blocked)
	}
	if !slices.Equal(e.host.typed, []string{l1Prompt}) {
		t.Fatalf("typed %q", e.host.typed)
	}
	eq(t, e.budget(), "1", "resend budget")
	if !slices.Equal(e.clock.slept, []time.Duration{3 * time.Second}) {
		t.Fatalf("waits %v", e.clock.slept)
	}
}

func TestAResendThatStaysBlockedSaysWhatBlockedItAndKeepsItsBudget(t *testing.T) {
	for _, c := range []struct {
		retry bool
		tries int
	}{{true, 2}, {false, 1}} {
		e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
		tries := 0
		blocked := func() (Redelivered, error) {
			tries++
			return Redelivered{Kind: RedeliveredNotAttempted, Reason: "transcript_unreadable", Retry: c.retry}, nil
		}
		e.host.answers = []func() (Redelivered, error){blocked, blocked, blocked}
		e.watch()
		eq(t, tries, c.tries, "attempts")
		e.wantUntouched("blocked before typing")
		eq(t, e.budget(), "0", "resend budget")
		eq(t, e.outcome(), "failed/ok", "turn")
		notes := e.notes()
		if len(notes) != 1 || !strings.Contains(notes[0], "試著自動重送時被擋下（transcript_unreadable）") || strings.Contains(notes[0], "已自動重送") {
			t.Fatalf("notes: %q", notes)
		}
	}
}

func TestAnUnprovenResendLeavesTheTurnUnknownAndHandsItToTheLateProof(t *testing.T) {
	for reason, answer := range map[string]func() (Redelivered, error){
		"still_in_box": func() (Redelivered, error) {
			return Redelivered{Kind: RedeliveredUnproven, Reason: "still_in_box"}, nil
		},
		"resend_error": func() (Redelivered, error) { return Redelivered{}, errors.New("herdr went away after typing") },
	} {
		t.Run(reason, func(t *testing.T) {
			e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
			e.host.answers = []func() (Redelivered, error){answer}
			e.watch()
			eq(t, len(e.host.typed), 1, "typed")
			eq(t, e.budget(), "1", "resend budget")
			eq(t, e.outcome(), "in_flight/unknown", "turn")
			eq(t, e.one("SELECT delivery_verified FROM turns WHERE id=?", e.turn), "0", "verified")
			notes := e.notes()
			if len(notes) != 1 || !strings.Contains(notes[0], "證明不了有送出（"+reason+"）") {
				t.Fatalf("notes: %q", notes)
			}
			if want := []string{e.run + "/" + e.bot + "/" + e.turn}; !slices.Equal(e.host.late, want) {
				t.Fatalf("late proof armed for %v, want %v", e.host.late, want)
			}
		})
	}
}

func TestAnUnprovenResendThatCannotBeRecordedIsOwedNotFailedAndNotTypedAgain(t *testing.T) {
	e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
	e.host.answers = []func() (Redelivered, error){func() (Redelivered, error) {
		return Redelivered{Kind: RedeliveredUnproven, Reason: "still_in_box"}, nil
	}}
	e.ddl("CREATE TRIGGER refuse_unknown BEFORE UPDATE OF delivery ON turns WHEN NEW.delivery='unknown' BEGIN SELECT RAISE(ABORT, 'injected: cannot record unknown delivery'); END")
	rechecks := 0
	e.clock.during = func(_ int, d time.Duration) {
		if d != StallRecheck {
			return
		}
		rechecks++
		eq(t, e.outcome(), "in_flight/ok", "owed turn")
		eq(t, len(e.host.late), 0, "late proof before the record")
		if rechecks == 2 {
			e.ddl("DROP TRIGGER refuse_unknown")
		}
	}
	e.watch()
	eq(t, rechecks, 2, "rechecks")
	eq(t, len(e.host.typed), 1, "typed")
	eq(t, e.outcome(), "in_flight/unknown", "turn")
	eq(t, len(e.host.late), 1, "late proofs")
	eq(t, len(e.notes()), 1, "notes")
}

func TestARefundThatCannotBeWrittenIsOwedBeforeTheNextClaim(t *testing.T) {
	e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
	e.host.answers = []func() (Redelivered, error){func() (Redelivered, error) {
		return Redelivered{Kind: RedeliveredNotAttempted, Reason: "pane_typed_unwritable", Retry: true}, nil
	}}
	e.ddl("CREATE TRIGGER refuse_refund BEFORE UPDATE OF resend_count ON turns WHEN NEW.resend_count < OLD.resend_count BEGIN SELECT RAISE(ABORT, 'injected refund failure'); END")
	rechecks := 0
	e.clock.during = func(_ int, d time.Duration) {
		if d != StallRecheck {
			return
		}
		rechecks++
		eq(t, e.budget(), "1", "claimed, refund still owed")
		eq(t, e.outcome(), "in_flight/ok", "turn")
		e.wantUntouched("refund owed")
		if rechecks == 2 {
			e.ddl("DROP TRIGGER refuse_refund")
		}
	}
	e.watch()
	eq(t, rechecks, 2, "rechecks")
	eq(t, len(e.host.typed), 1, "typed")
	eq(t, e.budget(), "1", "resend budget")
}

func TestAStallFailureThatCannotBeWrittenKeepsTheWatchdogUntilItCommits(t *testing.T) {
	e := l1New(t, "claude", "not logged in\n")
	e.ddl("CREATE TRIGGER refuse_stall_message BEFORE INSERT ON messages WHEN NEW.role='system' BEGIN SELECT RAISE(ABORT, 'injected stall write failure'); END")
	rechecks := 0
	e.clock.during = func(_ int, d time.Duration) {
		if d != StallRecheck {
			return
		}
		rechecks++
		eq(t, e.outcome(), "in_flight/ok", "turn while its note cannot be written")
		eq(t, len(e.host.events), 0, "events before the commit")
		if _, armed := e.gens.Current(e.run); !armed {
			t.Error("the watchdog gave up its timer")
		}
		e.ddl("DROP TRIGGER refuse_stall_message")
	}
	e.watch()
	eq(t, rechecks, 1, "rechecks")
	eq(t, e.outcome(), "failed/ok", "turn")
	notes := e.notes()
	if len(notes) != 1 || !strings.Contains(notes[0], "not logged in") {
		t.Fatalf("notes: %q", notes)
	}
}

func TestAResendThatCannotReadOrClaimIsUnreadableNotSkipped(t *testing.T) {
	e := l1New(t, "claude", fx(t, "effort_max_lost.txt"))
	e.ddl("ALTER TABLE bots RENAME TO bots_unreadable")
	if got := e.w.resendLocked(e.ctx, e.state(l1Prompt)); got.kind != resendUnreadable {
		t.Fatalf("unreadable bot: %+v", got)
	}
	e.ddl("ALTER TABLE bots_unreadable RENAME TO bots", "CREATE TRIGGER refuse_claim BEFORE UPDATE OF resend_count ON turns BEGIN SELECT RAISE(ABORT, 'injected: cannot claim a resend'); END")
	if got := e.w.resendLocked(e.ctx, e.state(l1Prompt)); got.kind != resendUnreadable {
		t.Fatalf("unwritable budget: %+v", got)
	}
	e.wantUntouched("cannot read or claim")
	e.ddl("DROP TRIGGER refuse_claim")
	if got := e.w.resendLocked(e.ctx, e.state(l1Prompt)); got.kind != resendSent {
		t.Fatalf("readable again: %+v", got)
	}
}

func TestAGroupPromptIsMatchedAndResentWithoutItsMentions(t *testing.T) {
	const bubble, delivered = "@AM-2-M @AM-3-X 請跑一次完整的測試並回報", "請跑一次完整的測試並回報"
	lost := fx(t, "effort_max_lost.txt")
	for name, c := range map[string]struct {
		screen string
		typed  []string
	}{
		"on screen": {strings.Replace(lost, "615330 tokens", "615330 tokens\n❯ "+delivered, 1), nil},
		"lost":      {lost, []string{delivered}},
	} {
		t.Run(name, func(t *testing.T) {
			e := l1New(t, "claude", c.screen)
			e.exec("UPDATE messages SET content=? WHERE turn_id=? AND role='user'", bubble, e.turn)
			e.exec("UPDATE turns SET prompt_text=? WHERE id=?", delivered, e.turn)
			e.watch()
			if !slices.Equal(e.host.typed, c.typed) {
				t.Fatalf("typed %q, want %q", e.host.typed, c.typed)
			}
		})
	}
}

func TestAWorkingAgentIsNeitherResentNorFailed(t *testing.T) {
	for name, set := range map[string]func(h *l1Host){
		"live spinner on screen":    func(h *l1Host) { h.screen = l1Busy },
		"hook activity on the turn": func(h *l1Host) { h.screen, h.hook = fx(t, "effort_max_lost.txt"), true },
	} {
		t.Run(name, func(t *testing.T) {
			e := l1New(t, "claude", l1Idle)
			set(e.host)
			e.watch()
			e.wantUntouched(name)
			eq(t, e.outcome(), "in_flight/ok", "turn")
			if err := e.w.failStalledLocked(e.ctx, e.state(l1Prompt)); err != nil {
				t.Fatal(err)
			}
			eq(t, e.outcome(), "in_flight/ok", "turn at the last check")
		})
	}
	e := l1New(t, "claude", l1Idle)
	if err := e.w.failStalledLocked(e.ctx, e.state(l1Prompt)); err != nil {
		t.Fatal(err)
	}
	eq(t, e.outcome(), "failed/ok", "an idle box without activity still fails")
}

func TestACodexTurnItsRolloutFinishedIsCollectedNotFailed(t *testing.T) {
	const session = "01a18888-1994-7000-8000-000000000099"
	e := l1New(t, "codex", "› "+l1Prompt+"\n\n• idle\n")
	home := e.writeRollout("codex", session, "2026/10/25", strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-10-25T10:00:01Z","payload":{"type":"task_started","turn_id":"native-1"}}`,
		`{"type":"response_item","timestamp":"2026-10-25T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + l1Prompt + `"}]}}`,
		`{"type":"event_msg","timestamp":"2026-10-25T10:00:05Z","payload":{"type":"task_complete","turn_id":"native-1","last_agent_message":"work finished successfully"}}`,
	}, "\n")+"\n")
	e.exec("UPDATE bots SET env_json=? WHERE id=?", jsonString(t, map[string]string{"CODEX_HOME": home}), e.bot)
	e.exec("UPDATE runs SET native_session_id=? WHERE id=?", session, e.run)
	e.exec("UPDATE turns SET created_at='2026-10-25T10:00:00Z', delivered_at='2026-10-25T10:00:01Z' WHERE id=?", e.turn)
	if err := e.w.failStalledLocked(e.ctx, e.state(l1Prompt)); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(e.turn), "completed", "turn")
	if got := e.replies(e.turn); !slices.Equal(got, []string{"work finished successfully"}) {
		t.Fatalf("reply %q", got)
	}
}

func TestARemoteBotGetsOneMoreSpoolScanBeforeItsDeadline(t *testing.T) {
	e := l1New(t, "claude", l1Busy)
	e.exec("UPDATE projects SET host='far' WHERE id='p'")
	e.watch()
	want := []time.Duration{secs(NudgeEarlySecs), secs(StallDeadlineSecs(true) - NudgeEarlySecs)}
	if !slices.Equal(e.clock.slept, want) || want[1] <= secs(StallSecs-NudgeEarlySecs) {
		t.Fatalf("waits %v, want %v", e.clock.slept, want)
	}
}
