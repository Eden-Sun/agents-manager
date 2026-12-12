package hostcrud

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type principalCtx struct{}

func init() {
	principalOf = func(ctx context.Context) (auth.Principal, bool) {
		p, ok := ctx.Value(principalCtx{}).(auth.Principal)
		return p, ok
	}
}

type memConfig struct {
	mu  sync.Mutex
	cfg config.Config
}

func (m *memConfig) Get() (config.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneCfg(m.cfg), nil
}

func (m *memConfig) Update(_ context.Context, edit func(*config.Config) error) error {
	m.mu.Lock()
	next := cloneCfg(m.cfg)
	if err := edit(&next); err != nil {
		m.mu.Unlock()
		return err
	}
	if err := configcheck.Validate(next); err != nil {
		m.mu.Unlock()
		return err
	}
	m.cfg = next
	m.mu.Unlock()
	return nil
}

func (m *memConfig) host(name string) (config.HostCfg, bool) {
	c, _ := m.Get()
	return findHost(c, name)
}

func cloneCfg(c config.Config) config.Config {
	c.Hosts = slices.Clone(c.Hosts)
	for i := range c.Hosts {
		c.Hosts[i].SSHOpts = slices.Clone(c.Hosts[i].SSHOpts)
	}
	c.Projects = slices.Clone(c.Projects)
	return c
}

type fakeHosts struct {
	mu        sync.Mutex
	conns     map[string]hosts.HostCfg
	ops       []string
	reconnErr string
	vanish    bool
}

func (f *fakeHosts) Apply(cfgs []hosts.HostCfg) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var changed []string
	next := map[string]hosts.HostCfg{}
	for _, c := range cfgs {
		next[c.Name] = c
		if old, ok := f.conns[c.Name]; !ok || hosts.CfgDiffers(old, c) {
			changed = append(changed, c.Name)
		}
	}
	f.conns = next
	f.ops = append(f.ops, "apply:"+strings.Join(changed, ","))
	return changed
}

func (f *fakeHosts) Remove(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.conns[name]
	delete(f.conns, name)
	f.ops = append(f.ops, "remove:"+name)
	return ok
}

func (f *fakeHosts) Reconnect(_ context.Context, name string) (bool, string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, "reconnect:"+name)
	if _, ok := f.conns[name]; !ok && name != LocalHost {
		return false, "", false
	}
	return f.reconnErr == "", f.reconnErr, true
}

func (f *fakeHosts) WaitFor(_ context.Context, name string) (bool, string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, "wait:"+name)
	if _, ok := f.conns[name]; !ok || f.vanish {
		return false, "", false
	}
	return true, "", true
}

func (f *fakeHosts) has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.conns[name]
	return ok
}

type emitted struct {
	kind    string
	payload any
}

type harness struct {
	t      *testing.T
	db     *sql.DB
	cfg    *memConfig
	hosts  *fakeHosts
	mu     sync.Mutex
	emits  []emitted
	shared map[string]bool
}

const seed = `INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/srv/p1','p1','local','t');`

func newHarness(t *testing.T, initial ...config.HostCfg) *harness {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed)
	_ = ro.Close()
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	rw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = rw.Close() })
	cfg := config.DefaultConfig()
	cfg.Hosts = append(cfg.Hosts, initial...)
	h := &harness{t: t, db: rw, cfg: &memConfig{cfg: cfg}, hosts: &fakeHosts{conns: map[string]hosts.HostCfg{}}, shared: map[string]bool{}}
	h.hosts.Apply(toHostCfgs(cfg.Hosts))
	h.hosts.ops = nil
	Bind(Env{
		Store:              h.cfg,
		Hosts:              h.hosts,
		LiveProjects:       DBLiveProjects(rw),
		BotsNeedingCleanup: DBBotsNeedingCleanup(rw, func(_ context.Context, host string) bool { return h.shared[host] }),
		Emit: func(_ context.Context, kind string, payload any) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.emits = append(h.emits, emitted{kind, payload})
		},
	})
	t.Cleanup(Unbind)
	return h
}

func (h *harness) exec(q string, args ...any) {
	h.t.Helper()
	if _, err := h.db.Exec(q, args...); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
}

func (h *harness) emitKinds() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, e := range h.emits {
		out = append(out, e.kind)
	}
	return out
}

type result struct {
	status int
	body   map[string]any
	raw    string
}

func (h *harness) do(fn func(*Handlers, http.ResponseWriter, *http.Request), kind auth.Kind, method, target, body string, pathValues ...string) result {
	h.t.Helper()
	return h.doCtx(context.Background(), fn, kind, method, target, body, pathValues...)
}

func (h *harness) doCtx(ctx context.Context, fn func(*Handlers, http.ResponseWriter, *http.Request), kind auth.Kind, method, target, body string, pathValues ...string) result {
	h.t.Helper()
	r := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(pathValues); i += 2 {
		r.SetPathValue(pathValues[i], pathValues[i+1])
	}
	p := auth.Principal{Kind: kind}
	if kind == auth.Bot {
		p.BotID = "b1"
	}
	r = r.WithContext(context.WithValue(r.Context(), principalCtx{}, p))
	w := httptest.NewRecorder()
	serve(fn).ServeHTTP(w, r)
	res := result{status: w.Code, raw: w.Body.String()}
	if strings.HasPrefix(res.raw, "{") {
		if err := json.Unmarshal(w.Body.Bytes(), &res.body); err != nil {
			h.t.Fatalf("decode %q: %v", res.raw, err)
		}
	}
	return res
}

func (h *harness) create(body string, query ...string) result {
	target := "/api/hosts"
	if len(query) > 0 {
		target += "?" + query[0]
	}
	return h.do((*Handlers).create, auth.User, http.MethodPost, target, body)
}

func (h *harness) remove(name string) result {
	return h.do((*Handlers).delete, auth.User, http.MethodDelete, "/api/hosts/"+name, "", "name", name)
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
