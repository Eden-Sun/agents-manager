package stuckturns

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const minute = time.Minute

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','k8','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane','test','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t1','c','r','web','in_flight','unknown','2026-01-01T00:00:00.000Z');
`

type fakeHost struct {
	mu        sync.Mutex
	e         *env
	emitted   []string
	messages  []string
	flushed   []string
	flushHeld []bool
	allowed   bool
	exact     *string
	home      string
	echoErr   error
	agyHold   bool
	recovery  Recovery
	recErr    error
	healed    []string
}

func (h *fakeHost) EmitTurn(_ context.Context, turn ports.TurnID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.emitted = append(h.emitted, turn)
}

func (h *fakeHost) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.messages = append(h.messages, m.Content)
}

func (h *fakeHost) FlushQueuedLocked(_ context.Context, g ports.BotLockGuard) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.flushed = append(h.flushed, g.BotID())
	h.flushHeld = append(h.flushHeld, g.Held())
	return nil
}

func (h *fakeHost) LocalTranscriptAllowed(context.Context, db.Bot, string) bool { return h.allowed }

func (h *fakeHost) CodexExactReply(context.Context, db.Bot, db.Run, []string) (string, bool) {
	if h.exact == nil {
		return "", false
	}
	return *h.exact, true
}

func (h *fakeHost) CodexHome(context.Context, db.Bot) (string, bool) { return h.home, h.home != "" }

func (h *fakeHost) TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	if h.echoErr != nil {
		return nil, h.echoErr
	}
	var out []string
	err := h.e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT content FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at, rowid", turn)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

func (h *fakeHost) AgyHolds(context.Context, db.Run, ports.TurnID) (bool, error) {
	return h.agyHold, nil
}

func (h *fakeHost) BeforeIdleClose(context.Context, db.Run, db.Turn) (Recovery, error) {
	return h.recovery, h.recErr
}

func (h *fakeHost) HealFailedPaste(_ context.Context, _ db.Run, turn db.Turn) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.healed = append(h.healed, turn.ID)
	return nil
}

type fakeHouse struct{ retained [][]string }

func (f *fakeHouse) SweepDeadPanes(context.Context) {}
func (f *fakeHouse) RetainRuns(_ context.Context, active []string) {
	f.retained = append(f.retained, active)
}
func (f *fakeHouse) RevokeAllOrphanedQueuedTurns(context.Context) {}
func (f *fakeHouse) SweepChildAlerts(context.Context)             {}
func (f *fakeHouse) SweepChildDone(context.Context)               {}

type env struct {
	t     *testing.T
	s     *Service
	h     *fakeHost
	store *db.CoreStore
	clock *portstest.FakeClock
	locks *appstate.BotLocks
	dir   string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	tasks := appstate.NewBackground()
	t.Cleanup(func() {
		tasks.Stop()
		tasks.Wait()
	})
	e := &env{t: t, store: store, clock: portstest.NewFakeClock(time.Now().UnixMilli()), locks: appstate.NewBotLocks(), dir: t.TempDir()}
	e.h = &fakeHost{e: e, allowed: true}
	e.s = New(Deps{Store: store, Clock: e.clock, Locks: e.locks, Files: localfs.New(), Tasks: tasks, Host: e.h, House: &fakeHouse{}})
	e.msg("t1", "user", "stuck prompt")
	return e
}

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) msg(turn, role, content string) {
	e.t.Helper()
	e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES (?, 'c', ?, ?, ?, 'web', 0, ?)",
		db.NewULID(), turn, role, content, db.Now())
}

func (e *env) scalar(query string, args ...any) string {
	e.t.Helper()
	var v sql.NullString
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&v)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return v.String
}

func (e *env) status(turn string) string {
	return e.scalar("SELECT status FROM turns WHERE id = ?", turn)
}

func (e *env) turnRow(id string) db.Turn {
	e.t.Helper()
	var turn *db.Turn
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		turn, err = db.Fetch[db.Turn](context.Background(), q, id)
		return err
	}); err != nil || turn == nil {
		e.t.Fatal("turn", id, err)
	}
	return *turn
}

func (e *env) runRow(id string) db.Run {
	e.t.Helper()
	var run *db.Run
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](context.Background(), q, id)
		return err
	}); err != nil || run == nil {
		e.t.Fatal("run", id, err)
	}
	return *run
}

func (e *env) systemNotes(turn string) []string {
	var out []string
	_ = e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT content FROM messages WHERE turn_id = ? AND role = 'system' ORDER BY created_at, rowid", turn)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return nil
	})
	return out
}

func (e *env) at(d time.Duration) ports.MonoTime { return e.clock.MonoNow() + ports.MonoTime(d) }

func (e *env) sweep(host *string, d time.Duration) []string {
	return e.s.SweepAt(context.Background(), host, e.at(d), 5*minute)
}

func (e *env) observeIdle() { e.s.timers.Observe("r", "idle", e.clock.MonoNow()) }

func (e *env) ageTurn(secs int) {
	e.exec("UPDATE turns SET created_at = ? WHERE id = 't1'", db.IsoIn(-int64(secs)))
}

func (e *env) hook(event string, processedAt string, extra map[string]any) {
	e.t.Helper()
	payload := map[string]any{"hook_event_name": event}
	for k, v := range extra {
		payload[k] = v
	}
	body, _ := json.Marshal(map[string]any{"bot_id": "b", "provider": "claude", "payload": payload})
	e.exec("INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at, processed_at) VALUES (?, 'b', 'claude', 'http', ?, ?, ?)",
		db.NewULID(), string(body), processedAt, processedAt)
}

func (e *env) writeTranscript(lines ...string) string {
	e.t.Helper()
	path := filepath.Join(e.dir, "transcript.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		e.t.Fatal(err)
	}
	e.exec("UPDATE runs SET transcript_path = ? WHERE id = 'r'", path)
	return path
}

func claudeUser(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	return string(b)
}

func claudeAssistant(stop string, parts any) string {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "stop_reason": stop, "content": parts}})
	return string(b)
}

func textPart(s string) []any { return []any{map[string]any{"type": "text", "text": s}} }

var errUnreadable = errors.New("unreadable")
