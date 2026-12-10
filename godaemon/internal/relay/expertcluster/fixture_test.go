package expertcluster

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeQuotas struct {
	mu sync.Mutex
	m  map[string]qm.Quota
}

func (f *fakeQuotas) Get(key string) (qm.Quota, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, ok := f.m[key]
	return q, ok
}

func (f *fakeQuotas) set(key string, q qm.Quota) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[key] = q
}

type noIdentities struct{}

func (noIdentities) IdentityForHost(string, string) (qm.IdentityCfg, bool) {
	return qm.IdentityCfg{}, false
}
func (noIdentities) HostToolsDetected(string) bool { return true }

type fiveHourSet map[string]bool

func (f fiveHourSet) NoFiveHour(key string) bool { return f[key] }

type menuMap map[string]map[string]int

func (m menuMap) MenuPositions(projectID string) map[string]int { return m[projectID] }

type fakeStarter struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeStarter) StartBot(_ context.Context, id string) error {
	f.mu.Lock()
	f.calls = append(f.calls, id)
	f.mu.Unlock()
	return nil
}

func (f *fakeStarter) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type env struct {
	t       *testing.T
	ctx     context.Context
	store   *db.CoreStore
	quotas  *fakeQuotas
	menu    menuMap
	starter *fakeStarter
	deps    *Deps
	pid     string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	e := &env{t: t, ctx: context.Background(), store: store, quotas: &fakeQuotas{m: map[string]qm.Quota{}}, menu: menuMap{}, pid: "p1"}
	e.starter = &fakeStarter{}
	e.deps = &Deps{Store: store, Quotas: e.quotas, Identities: noIdentities{}, FiveHour: fiveHourSet{}, Menu: e.menu,
		Deputy: &relay.Deps{Store: store, Locks: relay.NewLocks()}, Starter: e.starter}
	e.exec("INSERT INTO projects(id,path,label,host,created_at) VALUES(?,?,?,'local',?)", e.pid, "/tmp/p1", "p1", db.Now())
	return e
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(e.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(e.ctx, stmt, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) row(stmt string, args []any, dest ...any) {
	e.t.Helper()
	if err := e.store.Read(func(q db.CoreConn) error {
		ok, err := scanRow(e.ctx, q, stmt, args, dest...)
		if err == nil && !ok {
			err = sql.ErrNoRows
		}
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) claudeBot(name string) string {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES (?,?,?,'claude','[]',0,1,'tok','user',?)", id, e.pid, name, db.Now())
	return id
}

func (e *env) fakeRun(bot string) string {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES (?,?,'running','idle','ws-1',?, 'agent', 'test', ?)", id, bot, "pane-"+bot, db.Now())
	return id
}

func (e *env) expertMember(name, role, status string) string {
	e.t.Helper()
	id := e.claudeBot(name)
	e.exec("UPDATE bots SET role=?, model='claude-haiku-5-5' WHERE id=?", role, id)
	run := e.fakeRun(id)
	e.exec("UPDATE runs SET state='running', agent_status=?, runtime_role_policy=? WHERE id=?", status, e.pid+":local:expert:"+role, run)
	return id
}

func (e *env) status(bot, s string) {
	e.exec("UPDATE runs SET agent_status=? WHERE bot_id=?", s, bot)
}

func (e *env) expert() { e.exec("UPDATE projects SET mode='expert' WHERE id=?", e.pid) }

func (e *env) bot(id string) db.Bot {
	e.t.Helper()
	b, err := e.deps.bot(e.ctx, id)
	if err != nil || b == nil {
		e.t.Fatalf("bot %s: %v", id, err)
	}
	return *b
}

func (e *env) executors() []Member {
	e.t.Helper()
	ms, err := e.deps.ProjectExecutors(e.ctx, e.pid)
	if err != nil {
		e.t.Fatal(err)
	}
	return ms
}

func (e *env) clusters() []Cluster {
	e.t.Helper()
	cs, err := e.deps.ProjectClusters(e.ctx, e.pid)
	if err != nil {
		e.t.Fatal(err)
	}
	return cs
}

func (e *env) cluster(name string) *Cluster {
	for _, c := range e.clusters() {
		if c.Name == name {
			return &c
		}
	}
	return nil
}

func (e *env) claim(rid, to, cluster string) *string {
	e.t.Helper()
	got, err := e.deps.ClaimTarget(e.ctx, rid, to, cluster)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

func (e *env) insertRequest(rid, from, to, crid, cluster string) {
	e.t.Helper()
	e.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,cluster) VALUES(?,?,?,?,'p','[]','pending',?,?)",
		rid, from, to, crid, db.Now(), cluster)
}

func (e *env) state(rid string) (string, string, *string) {
	e.t.Helper()
	var state, to string
	var errText sql.NullString
	e.row("SELECT state,to_bot_id,error FROM relay_requests WHERE id=?", []any{rid}, &state, &to, &errText)
	if errText.Valid {
		return state, to, &errText.String
	}
	return state, to, nil
}

func critical() qm.Quota {
	now := db.Now()
	return qm.Quota{FiveHour: &qm.Window{UsedPct: 97, ResetsAt: sp("2999-01-01T00:00:00Z"), ObservedAt: &now}, UpdatedAt: now, Source: "test", Host: "local"}
}

func eventually(cond func() bool) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}
