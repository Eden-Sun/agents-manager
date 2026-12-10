package core

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	harnessSeed = `INSERT INTO projects (id,path,label,host,created_at) VALUES ('p1','/tmp','P1','local','2026-01-01T00:00:00.000Z');`
	uiToken     = "ui-core-token"
)

type env struct {
	t      *testing.T
	ctx    context.Context
	store  *db.CoreStore
	conn   *sql.DB
	live   string
	path   string
	rt     *Runtime
	cfg    *fakeConfig
	views  *fakeViews
	hooks  *fakeHooks
	emits  *emitLog
	reloc  *fakeRelocator
	deputy *fakeDeputy
}

type emitLog struct {
	mu  sync.Mutex
	all []string
}

func (l *emitLog) emit(kind string, payload map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, kind)
}

func (l *emitLog) kinds() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.all...)
}

func newEnv(t *testing.T) *env {
	t.Helper()
	live, ro := testdb.Fresh(t, harnessSeed)
	_ = ro.Close()
	shadow := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadow + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadow, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ctx: context.Background(), store: s, conn: rw, live: live, path: shadow,
		cfg: &fakeConfig{}, views: &fakeViews{}, hooks: &fakeHooks{}, emits: &emitLog{}, reloc: &fakeRelocator{}, deputy: &fakeDeputy{}}
	e.rt = &Runtime{Store: s, Emit: e.emits.emit, Config: e.cfg, Views: e.views, Projects: e.hooks, Relocator: e.reloc, Deputy: e.deputy,
		ExpertGate: func(string) sync.Locker { return &sync.Mutex{} }}
	return e
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(stmt, args...); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) bot(id, name, token string) {
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p1',?,'claude',?,?)", id, name, token, db.Now())
}

func (e *env) agm() string {
	id := db.NewULID()
	e.bot(id, "AGM", "agm-tok")
	if _, err := store.GetOrInit(e.ctx, e.store); err != nil {
		e.t.Fatal(err)
	}
	if err := store.SetEnv(e.ctx, e.store, id, "p1", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	if err := store.SetRoleEnv(e.ctx, e.store, store.RolePatrol, id, "p1", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) call(p auth.Principal, h handlerFunc, method, path, body string) (map[string]any, error) {
	e.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	segs := strings.Split(strings.Trim(path, "/"), "/")
	if len(segs) >= 3 {
		r.SetPathValue("id", strings.SplitN(segs[2], "?", 2)[0])
	}
	ctx := withPrincipal(r.Context(), p)
	return h(ctx, e.rt, r.WithContext(ctx))
}

var user = auth.Principal{Kind: auth.User}

func asBot(id string) auth.Principal { return auth.Principal{Kind: auth.Bot, BotID: id} }

func wantLc(t *testing.T, err error, kind ports.LcErrorKind, reason string) *ports.LcError {
	t.Helper()
	lc, ok := err.(*ports.LcError)
	if !ok {
		t.Fatalf("want LcError %s/%s, got %T %v", kind, reason, err, err)
	}
	if lc.Kind != kind || (reason != "" && lc.Body["reason"] != reason) {
		t.Fatalf("got %s %v %q, want %s/%s", lc.Kind, lc.Body, lc.Message, kind, reason)
	}
	return lc
}

type fakeConfig struct {
	mu       sync.Mutex
	created  []NewProjectCfg
	patches  []ProjectPatch
	restored []Relocation
	err      error
}

func (f *fakeConfig) CreateProject(_ context.Context, p NewProjectCfg) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.created = append(f.created, p)
	return nil
}

func (f *fakeConfig) PatchProject(_ context.Context, _ string, p ProjectPatch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.patches = append(f.patches, p)
	return nil
}

func (f *fakeConfig) RestoreProjectPath(_ context.Context, _ string, r Relocation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restored = append(f.restored, r)
	return nil
}

type fakeViews struct{}

func (fakeViews) StateJSON(context.Context) (map[string]any, error) {
	return map[string]any{"projects": []any{}}, nil
}

func (fakeViews) ViewForBot(_ context.Context, botID string) (map[string]any, error) {
	return map[string]any{"caller": botID}, nil
}

func (fakeViews) HostBaseline(context.Context) (HostBaselineView, error) {
	return HostBaselineView{Sync: map[string]string{"local": "ask"}}, nil
}

type fakeHooks struct {
	mu        sync.Mutex
	github    []string
	withdrawn []string
}

func (f *fakeHooks) DetectGitHub(_ context.Context, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.github = append(f.github, id)
}

func (f *fakeHooks) WithdrawDisabledSpecialists(_ context.Context, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withdrawn = append(f.withdrawn, id)
}

func (f *fakeHooks) ReconcileHost(context.Context, string) error { return nil }

type fakeRelocator struct {
	authErr  error
	rewrite  error
	released int
}

func (f *fakeRelocator) Authorize(context.Context, *string) error { return f.authErr }

func (f *fakeRelocator) Prepare(_ context.Context, _ string, raw string) (*Relocation, error) {
	return &Relocation{Old: "/old", New: raw, Host: "local", Label: "P1", Home: "/home", Release: func() { f.released++ }}, nil
}

func (f *fakeRelocator) RewriteDB(context.Context, string, Relocation) error { return f.rewrite }

type fakeDeputy struct {
	got []relay.DeputyCfg
	err error
}

func (f *fakeDeputy) ValidateTarget(_ context.Context, _ string, _ bool, cfg relay.DeputyCfg) error {
	f.got = append(f.got, cfg)
	return f.err
}

type upstreamSpy struct{ hits int }

func (u *upstreamSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/healthz" {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	u.hits++
	w.WriteHeader(http.StatusTeapot)
}

func routedEnv(t *testing.T) (*env, *upstreamSpy) {
	t.Helper()
	e := newEnv(t)
	t.Setenv(deps.P2GroupsEnv, group)
	up := &upstreamSpy{}
	deps.Configure(deps.Deps{DB: e.conn, DataDir: e.live, UIToken: auth.Fixed(uiToken), Upstream: up})
	t.Cleanup(deps.Reset)
	Configure(*e.rt)
	t.Cleanup(Reset)
	return e, up
}

func send(method, path, body string, h http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, vs := range h {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func botHeaders(id, token string) http.Header {
	h := http.Header{}
	h.Set("X-AM-Bot-Id", id)
	h.Set("X-AM-Bot-Token", token)
	return h
}

func userHeaders() http.Header {
	h := http.Header{}
	h.Set("X-AM-Token", uiToken)
	return h
}

func asService() auth.Principal { return auth.Principal{Kind: auth.Service, ServiceID: "svc"} }
