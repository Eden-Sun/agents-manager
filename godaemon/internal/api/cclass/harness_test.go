package cclass

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	harnessSeed = `INSERT INTO projects (id,path,label,created_at) VALUES ('p1','/tmp','P1','2026-01-01T00:00:00.000Z');`
	uiToken     = "ui-cclass-token"
)

type emitLog struct {
	mu   sync.Mutex
	evts []emitted
}

type emitted struct {
	kind    string
	payload map[string]any
}

func (e *emitLog) emit(kind string, payload map[string]any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.evts = append(e.evts, emitted{kind, payload})
}

func (e *emitLog) kinds() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.evts))
	for i, v := range e.evts {
		out[i] = v.kind
	}
	return out
}

type memConfig struct {
	mu  sync.Mutex
	cfg config.Config
	err error
}

func (m *memConfig) Get() (config.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg, nil
}

func (m *memConfig) Fresh(context.Context) (config.Config, error) { return m.Get() }

func (m *memConfig) Update(_ context.Context, edit func(*config.Config) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	next := m.cfg
	next.Updates.Auto = append([]string(nil), m.cfg.Updates.Auto...)
	if err := edit(&next); err != nil {
		return err
	}
	m.cfg = next
	return nil
}

type env struct {
	t     *testing.T
	ctx   context.Context
	conn  *sql.DB
	live  string
	rt    *Runtime
	cfg   *memConfig
	emits *emitLog
	up    *rustSpy
}

func newEnv(t *testing.T) *env {
	t.Helper()
	live, ro := testdb.Fresh(t, harnessSeed)
	_ = ro.Close()
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	bg, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e := &env{t: t, ctx: context.Background(), conn: rw, live: live, cfg: &memConfig{cfg: config.DefaultConfig()}, emits: &emitLog{}}
	e.rt = &Runtime{
		Store:      s,
		Config:     e.cfg,
		Emit:       e.emits.emit,
		Now:        func() time.Time { return time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC) },
		Sleep:      func(context.Context, time.Duration) bool { return false },
		Background: bg,
	}
	return e
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(stmt, args...); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) bot(name string) string {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p1',?,'claude',?,?)", id, name, name+"-tok", db.Now())
	return id
}

func (e *env) routed() {
	e.t.Helper()
	e.t.Setenv(deps.P2GroupsEnv, group)
	e.up = &rustSpy{}
	deps.Configure(deps.Deps{DB: e.conn, DataDir: e.live, UIToken: auth.Fixed(uiToken), Upstream: e.up})
	e.t.Cleanup(deps.Reset)
	Configure(*e.rt)
	e.t.Cleanup(Reset)
}

type rustSpy struct {
	mu   sync.Mutex
	hits int
}

func (u *rustSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/healthz" {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	u.mu.Lock()
	u.hits++
	u.mu.Unlock()
	w.WriteHeader(http.StatusTeapot)
}

func userHeaders() http.Header {
	h := http.Header{}
	h.Set("X-AM-Token", uiToken)
	return h
}

func botHeaders(id, token string) http.Header {
	h := http.Header{}
	h.Set("X-AM-Bot-Id", id)
	h.Set("X-AM-Bot-Token", token)
	return h
}

func send(method, path, body string, h http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, vs := range h {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

type result struct {
	status int
	body   map[string]any
	raw    string
}

func (e *env) call(h handlerFunc, kind auth.Kind, method, path, body string, pathValues ...string) result {
	return e.callReq(h, kind, httptest.NewRequest(method, path, strings.NewReader(body)), body != "", pathValues...)
}

func (e *env) callReq(h handlerFunc, kind auth.Kind, r *http.Request, jsonBody bool, pathValues ...string) result {
	e.t.Helper()
	if jsonBody {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(pathValues); i += 2 {
		r.SetPathValue(pathValues[i], pathValues[i+1])
	}
	p := auth.Principal{Kind: kind}
	if kind == auth.Bot {
		p.BotID = "some-bot"
	}
	w := httptest.NewRecorder()
	out, err := h(r.Context(), request{Request: r, rt: e.rt, principal: p})
	if err != nil {
		writeErr(w, err)
	} else if resp, ok := out.(response); ok {
		for k, v := range resp.headers {
			w.Header().Set(k, v)
		}
		if resp.body == nil {
			w.WriteHeader(resp.status)
		} else {
			writeJSON(w, resp.status, resp.body)
		}
	} else {
		writeJSON(w, http.StatusOK, out)
	}
	res := result{status: w.Code, raw: w.Body.String()}
	if strings.HasPrefix(strings.TrimSpace(res.raw), "{") {
		if err := json.Unmarshal(w.Body.Bytes(), &res.body); err != nil {
			e.t.Fatalf("decode %q: %v", res.raw, err)
		}
	}
	return res
}

func strs(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func requestFor(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

func (e *env) callWithHeaders(h handlerFunc, method, path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := requestFor(method, path, body)
	r.SetPathValue("name", "local")
	r.SetPathValue("pane_id", "w1:p1")
	w := httptest.NewRecorder()
	out, err := h(r.Context(), request{Request: r, rt: e.rt, principal: auth.Principal{Kind: auth.User}})
	if err != nil {
		writeErr(w, err)
		return w
	}
	resp := out.(response)
	for k, v := range resp.headers {
		w.Header().Set(k, v)
	}
	writeJSON(w, resp.status, resp.body)
	return w
}
