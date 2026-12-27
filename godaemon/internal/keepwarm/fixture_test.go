package keepwarm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var epoch = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

type fakeTurns struct {
	ports.TurnControl
	mu       sync.Mutex
	prompts  []ports.PromptRequest
	compacts []string
	script   []error
	sendErr  error
}

func (f *fakeTurns) SendPrompt(_ context.Context, r ports.PromptRequest) (ports.TurnID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompts = append(f.prompts, r)
	return "turn-fake", f.sendErr
}

func (f *fakeTurns) CompactBot(_ context.Context, bot ports.BotID, run *ports.RunID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.compacts = append(f.compacts, fmt.Sprintf("%s/%s", bot, *run))
	if len(f.script) == 0 {
		return nil
	}
	err := f.script[0]
	f.script = f.script[1:]
	return err
}

type fakeNotes struct {
	ports.SystemMessageWriter
	mu        sync.Mutex
	notes     []string
	keys      map[string]bool
	failFirst int
}

func (f *fakeNotes) AppendSystemMessageIdempotent(_ context.Context, _ ports.BotID, content string, key *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failFirst > 0 {
		f.failFirst--
		return errors.New("note store down")
	}
	if key != nil {
		if f.keys[*key] {
			return nil
		}
		f.keys[*key] = true
	}
	f.notes = append(f.notes, content)
	return nil
}

type fakeQuota struct {
	usedUp bool
	err    error
	asked  []string
}

func (f *fakeQuota) QuotaUsedUp(_ context.Context, bot db.Bot, _ db.Run) (bool, error) {
	f.asked = append(f.asked, bot.ID)
	return f.usedUp, f.err
}

type env struct {
	t       *testing.T
	ctx     context.Context
	conn    *sql.DB
	clock   *portstest.FakeClock
	windows *Windows
	ledger  *cacheclock.Clock
	turns   *fakeTurns
	notes   *fakeNotes
	events  *portstest.FakeEventSink
	quota   *fakeQuota
	s       *Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir, _ := testdb.Fresh(t, "INSERT INTO projects (id, path, label, created_at) VALUES ('p','/tmp/p','p','2026-01-01T00:00:00.000Z');")
	conn, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	e := &env{t: t, ctx: context.Background(), conn: conn, turns: &fakeTurns{}, notes: &fakeNotes{keys: map[string]bool{}}, quota: &fakeQuota{}}
	e.clock = portstest.NewFakeClock(ports.UnixMillis(epoch.UnixMilli()))
	e.windows = NewWindows(e.clock)
	e.ledger = cacheclock.New(e.windows, e.clock)
	e.events = portstest.NewFakeEventSink(&portstest.CallLog{})
	e.s = New(Deps{
		DB: portstest.NewFakeDBContext(conn), Turns: e.turns, Messages: e.notes, Events: e.events, Clock: e.clock,
		Windows: e.windows, Ledger: e.ledger, Quota: e.quota,
	})
	return e
}

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) bot(name, kind, agentStatus string) (db.Bot, db.Run) {
	e.t.Helper()
	bot := db.NewBot(name, "p", name, kind, "tok-"+name, isoAt(epoch))
	bot.IsPrimary = 1
	if err := db.Insert(e.ctx, e.conn, &bot); err != nil {
		e.t.Fatal(err)
	}
	run := db.NewRun("run-"+name, name, "running", isoAt(epoch))
	run.AgentStatus = agentStatus
	if err := db.Insert(e.ctx, e.conn, &run); err != nil {
		e.t.Fatal(err)
	}
	conv := db.NewConversation("conv-"+name, name, isoAt(epoch))
	if err := db.Insert(e.ctx, e.conn, &conv); err != nil {
		e.t.Fatal(err)
	}
	return bot, run
}

func (e *env) turn(bot db.Bot, id, crid, status, created, completed string) {
	e.t.Helper()
	turn := db.NewTurn(id, "conv-"+bot.ID, "web", status, created)
	turn.RunID = ptr("run-" + bot.ID)
	if crid != "" {
		turn.ClientRequestID = &crid
	}
	if completed != "" {
		turn.CompletedAt = &completed
	}
	if err := db.Insert(e.ctx, e.conn, &turn); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) systemNote(bot db.Bot, content string, at time.Time) {
	e.t.Helper()
	m := db.NewMessage(db.NewULID(), "conv-"+bot.ID, "system", content, "system", isoAt(at))
	if err := db.Insert(e.ctx, e.conn, &m); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) status(run db.Run, status string) db.Run {
	e.t.Helper()
	e.exec("UPDATE runs SET status_json = ? WHERE id = ?", status, run.ID)
	run.StatusJSON = &status
	return run
}

func (e *env) plan(bot db.Bot, run db.Run, now time.Time) *Plan {
	e.t.Helper()
	p, err := e.s.Plan(e.ctx, bot, run, now)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) wantStep(bot db.Bot, run db.Run, now time.Time, step Step) *Plan {
	e.t.Helper()
	p := e.plan(bot, run, now)
	if p == nil || p.Step != step {
		e.t.Fatalf("plan at %s = %+v, want step %d", isoAt(now), p, step)
	}
	return p
}

func (e *env) wantNone(bot db.Bot, run db.Run, now time.Time) {
	e.t.Helper()
	if p := e.plan(bot, run, now); p != nil {
		e.t.Fatalf("plan at %s = %+v, want none", isoAt(now), p)
	}
}

func (e *env) skipped(bot db.Bot) bool {
	e.t.Helper()
	at, err := e.s.SkipSince(e.ctx, bot.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return at != nil
}

func (e *env) receipt(bot db.Bot) string {
	var status string
	var written int
	err := e.conn.QueryRow("SELECT status, note_written FROM primary_cache_actions WHERE bot_id = ?", bot.ID).Scan(&status, &written)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return fmt.Sprintf("%s/%d", status, written)
}

func ptr[T any](v T) *T { return &v }

func minAgo(m int) string { return isoAt(epoch.Add(-time.Duration(m) * time.Minute)) }

func plus(m int) time.Time { return epoch.Add(time.Duration(m) * time.Minute) }

func tokens(n int) string {
	return fmt.Sprintf(`{"context_window":{"total_input_tokens":%d,"context_window_size":1000000,"used_percentage":45}}`, n)
}

const (
	fpA = `{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5}}`
	fpB = `{"cost":{"total_api_duration_ms":180},"context_window":{"total_output_tokens":9}}`
	fpC = `{"cost":{"total_api_duration_ms":260},"context_window":{"total_output_tokens":14}}`
)
