package start

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const baseSeed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/work/p','proj','local','t');`

type world struct {
	t     *testing.T
	store *db.CoreStore

	mu       sync.Mutex
	events   []string
	flushed  []ports.BotID
	settles  []string
	forkFrom map[ports.BotID]string
	sw       *startWorld
	rw       *restartWorld
}

func (w *world) log(s string) {
	w.mu.Lock()
	w.events = append(w.events, s)
	w.mu.Unlock()
}

func (w *world) seen(s string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, e := range w.events {
		if e == s {
			n++
		}
	}
	return n
}

func (w *world) EmitMessageAdded(_ context.Context, bot ports.BotID, m db.Message) {
	w.log("message_added:" + bot + ":" + m.ID)
}
func (w *world) EmitTurn(_ context.Context, turn ports.TurnID) { w.log("turn:" + turn) }
func (w *world) Emit(_ context.Context, kind string, bot *ports.BotID, payload map[string]any) {
	w.log(fmt.Sprintf("%s:%v", kind, payload["reason"]))
}
func (w *world) BotStatusChanged(_ context.Context, bot ports.BotID) error {
	w.log("status:" + bot)
	return nil
}
func (w *world) ScheduleFlushQueued(bot ports.BotID) {
	w.mu.Lock()
	w.flushed = append(w.flushed, bot)
	w.mu.Unlock()
}
func (w *world) RevokeOrphanedQueuedTurns(_ context.Context, bot ports.BotID, why string) []ports.TurnID {
	w.log("revoke_orphaned:" + bot)
	return nil
}
func (w *world) RevokeQueuedTurn(ctx context.Context, turn ports.TurnID, why string) (bool, error) {
	if w.rw.revoke != nil {
		return w.rw.revoke(turn)
	}
	var revoked *queue.Revoked
	if err := w.store.Write(ctx, func(q db.CoreConn) (err error) {
		revoked, err = queue.RevokeQueuedTurnTx(ctx, q, turn, why)
		return err
	}); err != nil || revoked == nil {
		return false, err
	}
	return true, nil
}
func (w *world) Schedule(run ports.RunID, how runstate.Settle) {
	w.mu.Lock()
	w.settles = append(w.settles, run+":"+string(how.Kind))
	w.mu.Unlock()
}
func (w *world) Insert(ctx context.Context, m messages.NewMessage) (out db.Message, err error) {
	err = w.store.Write(ctx, func(q db.CoreConn) (err error) {
		out, err = messages.InsertTx(ctx, q, m)
		return err
	})
	return out, err
}
func (w *world) ForkFrom(_ context.Context, bot ports.BotID) (*string, error) {
	if src, ok := w.forkFrom[bot]; ok {
		return &src, nil
	}
	return nil, nil
}
func (w *world) AgentName(label string, bot ports.BotID) string {
	return strings.ToLower(label) + "-" + strings.ToLower(bot[max(0, len(bot)-6):])
}

type env struct {
	*world
	svc *Service
}

func newEnv(t *testing.T, seed string) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, baseSeed+seed)
	w := &world{t: t, store: store, forkFrom: map[ports.BotID]string{}, sw: &startWorld{herdr: newFakeHerdr(), identities: map[string]*ports.IdentityInfo{}, loggedOut: map[string]bool{}, recheck: map[string]*bool{}}, rw: newRestartWorld()}
	tasks := appstate.NewBackground()
	t.Cleanup(tasks.Stop)
	svc, err := New(Deps{
		Store: store, Locks: appstate.NewBotLocks(), Clock: portstest.NewFakeClock(0), Tasks: tasks,
		Events: w, Status: w, Queue: w, Settle: w, Messages: w, Forks: w, Naming: w,
		Hosts: w, Routes: w, Identities: w, Preflight: w, Launcher: w, Flags: w, Transcripts: w, Nudges: w, Effects: w, API: w,
		Jobs: w, Intents: w, Holds: w, Stopper: w, Exits: w, Child: w, ChildSafety: w, Prompts: w, Sends: w,
	})
	if err != nil {
		t.Fatal(err)
	}
	store.OnRunUp(func(bot ports.BotID) {
		svc.ClearStartPause(bot)
		w.ScheduleFlushQueued(bot)
	})
	return &env{world: w, svc: svc}
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) strings(stmt string, args ...any) []*string {
	e.t.Helper()
	var out []*string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v sql.NullString
			if err := rows.Scan(&v); err != nil {
				return err
			}
			if v.Valid {
				s := v.String
				out = append(out, &s)
			} else {
				out = append(out, nil)
			}
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) values(stmt string, args ...any) []string {
	e.t.Helper()
	var out []string
	for _, v := range e.strings(stmt, args...) {
		out = append(out, str(v))
	}
	return out
}

func (e *env) count(stmt string, args ...any) int {
	e.t.Helper()
	got := e.values(stmt, args...)
	if len(got) != 1 {
		e.t.Fatalf("%s returned %d rows", stmt, len(got))
	}
	var n int
	fmt.Sscan(got[0], &n)
	return n
}

func (e *env) bot(name, kind string) db.Bot {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,?,?,?,?,?)", id, "p", name, kind, "h-"+id, db.Now())
	b, err := fetchBot(context.Background(), e.svc, id)
	if err != nil || b == nil {
		e.t.Fatal(err)
	}
	return *b
}

func (e *env) conv(bot ports.BotID) string {
	e.t.Helper()
	c, err := e.svc.conversationID(context.Background(), bot)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *env) systemNotes(conv string) []string {
	return e.values("SELECT content FROM messages WHERE conversation_id = ? AND role = 'system' ORDER BY created_at, rowid", conv)
}

func ptrs(vs []*string) []string {
	out := []string{}
	for _, v := range vs {
		if v == nil {
			out = append(out, "<nil>")
		} else {
			out = append(out, *v)
		}
	}
	return out
}

func sameList(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
