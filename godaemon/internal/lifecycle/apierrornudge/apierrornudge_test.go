package apierrornudge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	errLine = "API Error: Connection lost mid-response. Please try again."
	seed    = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');`
)

func TestOnlyTransientErrorsCount(t *testing.T) {
	for _, l := range []string{
		"API Error: Connection lost mid-response. Please try again.",
		"API Error: Connection error.",
		"API Error: 529 {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}",
		"API Error: Overloaded",
		"API Error: 500 Internal server error",
		"API Error: 502 Bad Gateway",
		"API Error: 503 Service Unavailable",
		"API Error: 504 Gateway Timeout",
		"API Error: Request timed out.",
		"API Error: read ECONNRESET",
		"API Error: timeout of 600000ms exceeded",
	} {
		if !IsTransient(l) {
			t.Errorf("must be transient: %s", l)
		}
	}
	for _, l := range []string{
		"You've reached your Fable limit. Run /usage-credits to continue.",
		"You've hit your session limit · resets 3pm",
		"模型目前滿載，請換模型或稍後再試（Selected model is at capacity. Please try a different model.）",
		"OpenAI 資安過濾擋掉了這次回覆，請改寫請求、避開觸發的內容後重送（This content can’t be shown）",
		"API Error: 400 {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"bad\"}}",
		"API Error: 401 authentication_error",
		"API Error: 403 Forbidden",
		"API Error: 429 rate limit",
		"API Error: 404 not_found_error",
		"API Error: 15032 something",
		"",
	} {
		if IsTransient(l) {
			t.Errorf("must not be transient: %s", l)
		}
	}
}

func TestSummaryIsTrimmed(t *testing.T) {
	if got := summary("⏺ API Error: Connection lost"); got != "API Error: Connection lost" {
		t.Fatalf("summary = %q", got)
	}
	if n := utf8.RuneCountInString(summary(strings.Repeat("x", 200))); n != 80 {
		t.Fatalf("summary length = %d", n)
	}
}

type heldTasks struct {
	mu   sync.Mutex
	jobs []func(context.Context)
}

func (*heldTasks) PortMode() ports.Mode { return ports.ModeReplay }
func (h *heldTasks) Go(_ context.Context, _ string, fn func(context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.jobs = append(h.jobs, fn)
}
func (*heldTasks) Wait() {}

type nudge struct{ conv, bot, text, crid, from string }

type env struct {
	t        *testing.T
	store    *db.CoreStore
	clock    *portstest.FakeClock
	tasks    *heldTasks
	svc      *Service
	holds    map[string]time.Time
	nudges   []nudge
	flushed  []string
	mu       sync.Mutex
	captures []string
	screenAt int
	n        int
}

func setup(t *testing.T) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	e := &env{t: t, store: store, clock: portstest.NewFakeClock(1_800_000_000_000), tasks: &heldTasks{}, holds: map[string]time.Time{}, screenAt: -1}
	e.svc = New(Deps{
		Store: store, Clock: e.clock, Locks: portstest.NewFakeBotLock(), Tasks: e.tasks,
		Capture: func(_ context.Context, bot, run string) (bool, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.captures = append(e.captures, bot+"/"+run)
			if e.screenAt < 0 {
				return false, errors.New("pane unreadable")
			}
			return len(e.captures) > e.screenAt, nil
		},
		HoldOf: func(bot ports.BotID) (time.Time, bool) {
			at, ok := e.holds[string(bot)]
			return at, ok
		},
		QueueNudge: func(ctx context.Context, conv, bot, text, crid, from string) (string, error) {
			e.nudges = append(e.nudges, nudge{conv, bot, text, crid, from})
			turn := db.NewULID()
			e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, created_at) VALUES (?,?,'web','queued','pending',?,?)", turn, conv, crid, db.Now())
			e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, created_at) VALUES (?,?,?,'user',?,'web',?,?)", db.NewULID(), conv, turn, text, from, db.Now())
			return turn, nil
		},
		Flush: func(bot ports.BotID) { e.flushed = append(e.flushed, string(bot)) },
	})
	return e
}

func (e *env) exec(sqlText string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), sqlText, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", sqlText, err)
	}
}

func (e *env) bot(kind string) string {
	e.n++
	id := fmt.Sprintf("bot-%d", e.n)
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?, 'p', ?, ?, ?, 't')", id, id, kind, "h-"+id)
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,'t')", "c-"+id, id)
	return id
}

func (e *env) addTurn(bot, run, status string, crid *string) string {
	id := db.NewULID()
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at) VALUES (?,?,?,'web',?,'ok',?,?)", id, "c-"+bot, run, status, crid, db.Now())
	return id
}

func (e *env) cut(bot, line string, crid *string) (string, string) {
	run := db.NewULID()
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, turn_error) VALUES (?,?,'running','idle','2026-11-04T00:00:00Z',?)", run, bot, line)
	return run, e.addTurn(bot, run, "failed", crid)
}

func (e *env) queued(bot string) [][2]string {
	e.t.Helper()
	var out [][2]string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT m.content, COALESCE(m.relay_from,'') FROM turns t JOIN messages m ON m.turn_id = t.id WHERE t.conversation_id = ? AND t.status = 'queued'", "c-"+bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r [2]string
			if err := rows.Scan(&r[0], &r[1]); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func TestATransientCutIsNudgedOnceWithTheDaemonAsSender(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	bot := e.bot("claude")
	run, turn := e.cut(bot, errLine, nil)
	e.svc.Arm(ctx, bot, run)
	if len(e.tasks.jobs) != 1 {
		t.Fatalf("arming schedules one delayed check, got %d", len(e.tasks.jobs))
	}
	if !e.svc.Check(ctx, bot) {
		t.Fatal("the nudge must be queued")
	}
	q := e.queued(bot)
	if len(q) != 1 || !strings.Contains(q[0][0], "API 斷線截斷") || !strings.Contains(q[0][0], "Connection lost") || q[0][1] != "daemon" {
		t.Fatalf("queued = %v", q)
	}
	if len(e.nudges) != 1 || e.nudges[0].crid != CRIDPrefix+turn || len(e.flushed) != 1 {
		t.Fatalf("nudges = %+v flushed = %v", e.nudges, e.flushed)
	}
	e.svc.Arm(ctx, bot, run)
	if e.svc.Check(ctx, bot) {
		t.Fatal("the same cut turn is nudged once")
	}
}

func TestNonTransientErrorsAreNotArmed(t *testing.T) {
	e := setup(t)
	for _, line := range []string{"API Error: 400 invalid_request_error", "You've reached your Fable limit. Run /usage-credits", "API Error: 403 Forbidden"} {
		bot := e.bot("claude")
		run, _ := e.cut(bot, line, nil)
		e.svc.Arm(context.Background(), bot, run)
		if e.svc.Check(context.Background(), bot) || len(e.queued(bot)) != 0 {
			t.Fatalf("must not nudge: %s", line)
		}
	}
	bot := e.bot("codex")
	run, _ := e.cut(bot, errLine, nil)
	e.svc.Arm(context.Background(), bot, run)
	if e.svc.Check(context.Background(), bot) {
		t.Fatal("only claude is nudged")
	}
}

func TestACutNudgeIsNotNudgedAgain(t *testing.T) {
	e := setup(t)
	bot := e.bot("claude")
	prev := "api-error-nudge:prev"
	run, _ := e.cut(bot, errLine, &prev)
	e.svc.Arm(context.Background(), bot, run)
	if e.svc.Check(context.Background(), bot) || len(e.queued(bot)) != 0 {
		t.Fatal("a nudge that was itself cut short is not nudged again")
	}
}

func TestActivityInTheWindowCancels(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for _, c := range []string{"working", "blocked", "new_turn", "queued", "in_flight", "interrupt", "cleared", "other_run"} {
		bot := e.bot("claude")
		run, _ := e.cut(bot, errLine, nil)
		e.svc.Arm(ctx, bot, run)
		switch c {
		case "working", "blocked":
			e.exec("UPDATE runs SET agent_status=? WHERE id=?", c, run)
		case "new_turn":
			e.addTurn(bot, run, "completed", nil)
		case "queued":
			e.addTurn(bot, run, "queued", nil)
		case "in_flight":
			e.addTurn(bot, run, "in_flight", nil)
		case "interrupt":
			e.holds[bot] = e.clock.Now()
		case "cleared":
			e.exec("UPDATE runs SET turn_error=NULL WHERE id=?", run)
		default:
			e.exec("UPDATE runs SET state='exited' WHERE id=?", run)
		}
		before := len(e.queued(bot))
		if e.svc.Check(ctx, bot) {
			t.Errorf("%s must cancel the nudge", c)
		}
		if got := len(e.queued(bot)); got != before {
			t.Errorf("%s: queued %d -> %d", c, before, got)
		}
	}
	if len(e.nudges) != 0 {
		t.Fatalf("nothing may be queued, got %+v", e.nudges)
	}
}

func TestAnInterruptBeforeTheErrorDoesNotCancel(t *testing.T) {
	e := setup(t)
	bot := e.bot("claude")
	run, _ := e.cut(bot, errLine, nil)
	e.holds[bot] = e.clock.Now().Add(-time.Minute)
	e.svc.Arm(context.Background(), bot, run)
	if !e.svc.Check(context.Background(), bot) {
		t.Fatal("an interrupt older than the error is not a reason to stay silent")
	}
}

func TestACancelledWaitDoesNotFire(t *testing.T) {
	e := setup(t)
	bot := e.bot("claude")
	run, _ := e.cut(bot, errLine, nil)
	e.svc.Arm(context.Background(), bot, run)
	e.svc.Cancel(bot)
	if e.svc.Check(context.Background(), bot) {
		t.Fatal("a cancelled wait must not fire")
	}
}

func (e *env) runCapture(bot, run string) bool {
	done := make(chan bool, 1)
	go func() { done <- e.svc.CaptureAfterStopFailure(context.Background(), bot, run, CaptureDelays) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case ok := <-done:
			return ok
		default:
		}
		if time.Now().After(deadline) {
			e.t.Fatal("capture did not finish")
		}
		if e.clock.Waiters() > 0 {
			e.clock.Advance(8 * time.Second)
		} else {
			time.Sleep(time.Millisecond)
		}
	}
}

func (e *env) captureCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.captures)
}

func TestAStopFailureRereadsTheScreenUntilTheErrorLineShowsUp(t *testing.T) {
	e := setup(t)
	bot := e.bot("claude")
	run, _ := e.cut(bot, errLine, nil)
	e.svc.AfterAPIStopFailure(ports.BotID(bot), ports.RunID(run))
	if got, ok := e.svc.PendingCapture(bot); !ok || got != run || len(e.tasks.jobs) != 1 {
		t.Fatalf("the stop failure must be remembered and one capture scheduled, got %q %v jobs=%d", got, ok, len(e.tasks.jobs))
	}
	e.screenAt = 2
	if !e.runCapture(bot, run) {
		t.Fatal("the third read sees the error line: capture and arm")
	}
	if n := e.captureCount(); n != 3 {
		t.Fatalf("captures = %d", n)
	}
	if _, ok := e.svc.PendingCapture(bot); ok {
		t.Fatal("a captured stop failure is no longer pending")
	}
	if !e.svc.Check(context.Background(), bot) {
		t.Fatal("the capture must have armed the nudge")
	}
}

func TestAStopFailureWithNoErrorLineGivesUpAndANewerOneTakesOver(t *testing.T) {
	e := setup(t)
	bot := e.bot("claude")
	run, _ := e.cut(bot, errLine, nil)
	e.svc.AfterAPIStopFailure(ports.BotID(bot), ports.RunID(run))
	e.screenAt = 99
	if e.runCapture(bot, run) || e.captureCount() != len(CaptureDelays) {
		t.Fatalf("every delay is tried once and then it gives up, captures=%d", e.captureCount())
	}
	if _, ok := e.svc.PendingCapture(bot); ok {
		t.Fatal("giving up clears the pending run")
	}
	e.svc.AfterAPIStopFailure(ports.BotID(bot), "newer-run")
	e.mu.Lock()
	e.captures = nil
	e.mu.Unlock()
	if e.runCapture(bot, run) || e.captureCount() != 0 {
		t.Fatalf("a newer stop failure takes over without another read, captures=%d", e.captureCount())
	}
	if got, ok := e.svc.PendingCapture(bot); !ok || got != "newer-run" {
		t.Fatalf("the newer pending run stays, got %q %v", got, ok)
	}
	e.svc.RetainBots(nil)
	if _, ok := e.svc.PendingCapture(bot); ok {
		t.Fatal("a bot that is gone keeps no ledger")
	}
}

func TestTheSQLAndTextAreTakenVerbatimFromRust(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/api_error_nudge.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Join(strings.Fields(string(raw)), " ")
	for _, s := range []string{sqlVerdict, nudgeText("{reason}"), `"` + CRIDPrefix + `"`} {
		if !strings.Contains(src, strings.Join(strings.Fields(s), " ")) {
			t.Errorf("not in api_error_nudge.rs: %s", s)
		}
	}
}
