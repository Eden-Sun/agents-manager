package reconcile

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const fixtureSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-local', '/tmp', 'local', 'local', '2026-01-01T00:00:00.000Z');
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-far', '/x', 'far', 'far', '2026-01-01T00:00:00.000Z');
`

type env struct {
	t     *testing.T
	store *db.CoreStore
	raw   *sql.DB
	n     int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	t.Parallel()
	store, path := testdb.ShadowStore(t, fixtureSeed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return &env{t: t, store: store, raw: raw}
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) scalar(stmt string, args ...any) any {
	e.t.Helper()
	var out any
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return sql.ErrNoRows
		}
		return rows.Scan(&out)
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
	return out
}

func (e *env) strings(stmt string, args ...any) []string {
	e.t.Helper()
	var out []string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), stmt, args...)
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
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
	return out
}

func (e *env) bot(name, kind, project string) string {
	e.t.Helper()
	e.n++
	id := fmt.Sprintf("bot-%02d-%s", e.n, name)
	e.exec("INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at, position) VALUES (?,?,?,?,'[]',0,1,'tok',?,?)",
		id, project, name, kind, db.Now(), e.n)
	return id
}

func (e *env) run(botID, state, status string) string {
	e.t.Helper()
	e.n++
	id := fmt.Sprintf("run-%02d", e.n)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES (?,?,?,?,?,'test',?)",
		id, botID, state, status, "pane-"+botID, db.Now())
	return id
}

func (e *env) pending(name, kind, notice string) (string, string) {
	e.t.Helper()
	b := e.bot(name, kind, "p-local")
	r := e.run(b, "running", "idle")
	e.exec("UPDATE runs SET update_notice=? WHERE id=?", notice, r)
	return b, r
}

func (e *env) activeRunID(botID string) string {
	e.t.Helper()
	var run *db.Run
	if err := e.store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(context.Background(), q, botID)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	if run == nil {
		return ""
	}
	return run.ID
}

func (e *env) hide(table string) {
	e.t.Helper()
	if _, err := e.raw.Exec("ALTER TABLE " + table + " RENAME TO hidden_" + table); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) unhide(table string) {
	e.t.Helper()
	if _, err := e.raw.Exec("ALTER TABLE hidden_" + table + " RENAME TO " + table); err != nil {
		e.t.Fatal(err)
	}
}

type event struct {
	kind string
	data map[string]any
}

type recorder struct {
	mu     sync.Mutex
	events []event
	cond   chan struct{}
}

func newRecorder() *recorder { return &recorder{cond: make(chan struct{}, 1)} }

func (r *recorder) Emit(_ context.Context, kind string, payload any) error {
	m, _ := payload.(map[string]any)
	r.mu.Lock()
	r.events = append(r.events, event{kind: kind, data: m})
	r.mu.Unlock()
	select {
	case r.cond <- struct{}{}:
	default:
	}
	return nil
}

func (r *recorder) snapshot() []event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]event(nil), r.events...)
}

func (r *recorder) find(pred func(event) bool) (event, bool) {
	for _, ev := range r.snapshot() {
		if pred(ev) {
			return ev, true
		}
	}
	return event{}, false
}

func (r *recorder) waitFor(t *testing.T, what string, pred func(event) bool) event {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		if ev, ok := r.find(pred); ok {
			return ev
		}
		select {
		case <-r.cond:
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatalf("timed out waiting for %s: %+v", what, r.snapshot())
		}
	}
}

type fakeJobs struct {
	mu      sync.Mutex
	screens map[string]uint32
	known   map[string]uint32
}

func newJobs() *fakeJobs { return &fakeJobs{screens: map[string]uint32{}, known: map[string]uint32{}} }

func (j *fakeJobs) setScreen(pane string, n uint32) {
	j.mu.Lock()
	j.screens[pane] = n
	j.mu.Unlock()
}

func (j *fakeJobs) record(run string, n uint32) {
	j.mu.Lock()
	j.known[run] = n
	j.mu.Unlock()
}

func (j *fakeJobs) Refresh(_ context.Context, run db.Run, kind string) bool {
	if run.State != "running" || run.PaneID == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	n, ok := j.screens[*run.PaneID]
	if ok {
		j.known[run.ID] = n
	}
	return ok
}

func (j *fakeJobs) ReadOnce(_ context.Context, run db.Run, _ string) (uint32, bool) {
	j.Refresh(context.Background(), run, "")
	j.mu.Lock()
	defer j.mu.Unlock()
	n, ok := j.known[run.ID]
	return n, ok
}

func (j *fakeJobs) Known(runID string) (uint32, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	n, ok := j.known[runID]
	return n, ok
}

type fakeHosts struct {
	mu      sync.Mutex
	current map[string]uint64
}

func newHosts() *fakeHosts { return &fakeHosts{current: map[string]uint64{"local": 1}} }

func (h *fakeHosts) set(host string, gen uint64) {
	h.mu.Lock()
	h.current[host] = gen
	h.mu.Unlock()
}

func (h *fakeHosts) IsCurrent(_ context.Context, f ports.HostFence) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	g, ok := h.current[f.HostID]
	return ok && g == f.Generation
}

type restartCall struct {
	bot   string
	opts  ports.StartOpts
	fence *ports.HostFence
}

type fakeLifecycle struct {
	e          *env
	jobs       *fakeJobs
	mu         sync.Mutex
	restartErr map[string]error
	startErr   map[string]error
	dead       map[string]bool
	restarts   []restartCall
	starts     []string
	exited     []string
	statuses   []string
}

func newLifecycle(e *env) *fakeLifecycle {
	return &fakeLifecycle{e: e, restartErr: map[string]error{}, startErr: map[string]error{}, dead: map[string]bool{}}
}

func (l *fakeLifecycle) newRun(botID string) string {
	id := db.NewULID()
	l.e.exec("UPDATE runs SET state='exited', ended_at=? WHERE bot_id=? AND state IN ('starting','running','stopping')", db.Now(), botID)
	l.e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'running','idle',?)", id, botID, db.Now())
	return id
}

func (l *fakeLifecycle) RestartBot(_ context.Context, botID string, opts ports.StartOpts, fence *ports.HostFence) (string, error) {
	l.mu.Lock()
	l.restarts = append(l.restarts, restartCall{bot: botID, opts: opts, fence: fence})
	err := l.restartErr[botID]
	l.mu.Unlock()
	if err != nil {
		return "", err
	}
	if opts.RefuseBackgroundJobs && l.jobs != nil {
		l.jobs.mu.Lock()
		n := l.jobs.screens["pane-"+botID]
		l.jobs.mu.Unlock()
		if n > 0 {
			return "", ports.NewLcConflict("not_idle", map[string]any{"bot_id": botID, "busy": fmt.Sprintf("background_jobs:%d", n)})
		}
	}
	return l.newRun(botID), nil
}

func (l *fakeLifecycle) StartBot(_ context.Context, botID string, opts ports.StartOpts) (string, error) {
	l.mu.Lock()
	l.starts = append(l.starts, botID)
	err := l.startErr[botID]
	l.mu.Unlock()
	if err != nil {
		return "", err
	}
	return l.newRun(botID), nil
}

func (l *fakeLifecycle) RunAlive(_ context.Context, run db.Run, _ db.Bot) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.dead[run.ID]
}

func (l *fakeLifecycle) MarkRunExited(_ context.Context, runID, _ string) {
	l.mu.Lock()
	l.exited = append(l.exited, runID)
	l.mu.Unlock()
	l.e.exec("UPDATE runs SET state='exited', ended_at=? WHERE id=?", db.Now(), runID)
}

func (l *fakeLifecycle) EmitBotStatus(_ context.Context, botID string) {
	l.mu.Lock()
	l.statuses = append(l.statuses, botID)
	l.mu.Unlock()
}

func (l *fakeLifecycle) restartCount(botID string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, c := range l.restarts {
		if c.bot == botID {
			n++
		}
	}
	return n
}

func (l *fakeLifecycle) startCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.starts)
}

type supLock struct{ mu sync.Mutex }

func (s *supLock) LockSupervisor(ctx context.Context) (func(), error) {
	s.mu.Lock()
	return s.mu.Unlock, nil
}

var errInjected = errors.New("injected")
