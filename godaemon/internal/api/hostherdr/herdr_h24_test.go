package hostherdr

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrintegration"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrupgrade"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type h24Rec struct {
	mu    sync.Mutex
	calls []string
}

func (r *h24Rec) add(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, name)
}

func (r *h24Rec) count(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if c == name {
			n++
		}
	}
	return n
}

type h24Hosts struct{ r *h24Rec }

func (h h24Hosts) IsSharedHost(_ context.Context, _ string) bool {
	h.r.add("hosts.is_shared")
	return false
}

func (h h24Hosts) SessionForHost(_ string) (string, bool) {
	h.r.add("hosts.session")
	return "", false
}

func (h h24Hosts) Names() []string {
	h.r.add("hosts.names")
	return []string{"box1"}
}

func (h h24Hosts) Connected(_ string) bool { return true }

type h24Windows struct{ r *h24Rec }

func (x h24Windows) OpenAs(_ context.Context, _ int64, _, _ string) (*herdrupgrade.Window, error) {
	x.r.add("upgrade.window_open")
	return nil, nil
}

func (x h24Windows) CloseAs(_ context.Context, _ herdrupgrade.Window, _ string, _ *string) ([]string, error) {
	x.r.add("upgrade.window_close")
	return nil, nil
}

type h24Upstream struct {
	herdrupgrade.Upstream
	r *h24Rec
}

func (u h24Upstream) BehindTargetForHost(_, _ string) (string, bool) {
	u.r.add("upgrade.behind")
	return "", false
}

type h24BotsStub struct{ herdrupgrade.Bots }

type h24PingStub struct{ herdrupgrade.Pinger }

type h24Tools struct{}

func (h24Tools) Snapshot(_ string) (tools.HostTools, bool) { return tools.HostTools{}, false }

type h24IntegrationOps struct{ r *h24Rec }

func (o h24IntegrationOps) Status(_ context.Context, _ string) (string, error) {
	o.r.add("integration.status")
	return "", nil
}

func (o h24IntegrationOps) Install(_ context.Context, _, _ string) (string, error) {
	o.r.add("integration.install")
	return "", nil
}

func h24Wire(t *testing.T, r *h24Rec, store *db.CoreStore) {
	t.Helper()
	up, err := herdrupgrade.New(herdrupgrade.Deps{
		Store:    store,
		Registry: herdrupgrade.NewRegistry(),
		Windows:  h24Windows{r},
		Hosts:    h24Hosts{r},
		Upstream: h24Upstream{r: r},
		OpsFor: func(_ context.Context, _ string) (herdrupgrade.Ops, bool) {
			r.add("upgrade.ops_for")
			return nil, false
		},
		Bots:           h24BotsStub{},
		Ping:           h24PingStub{},
		RefreshVersion: func(context.Context, string) {},
		Emit:           func(context.Context, string, any) error { r.add("emit"); return nil },
		Tasks:          &portstest.FakeBgTasks{},
		Clock:          portstest.NewFakeClock(0),
		DataDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	integ, err := herdrintegration.New(herdrintegration.Deps{
		Hosts: h24Hosts{r},
		Tools: h24Tools{},
		Ops:   h24IntegrationOps{r},
		Emit:  func(context.Context, string, any) error { r.add("emit"); return nil },
		Clock: portstest.NewFakeClock(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	Configure(Runtime{Upgrade: up, Integration: integ})
	t.Cleanup(Reset)
}

const (
	h24UIToken = "ui-h24-token"
	h24Bot     = "h24-bot"
	h24BotTok  = "h24-bot-tok"
)

type h24Env struct {
	t        *testing.T
	ro       *sql.DB
	rec      *h24Rec
	upstream []string
	handler  http.Handler
}

func h24Setup(t *testing.T) *h24Env {
	t.Helper()
	core, _ := testdb.ShadowStore(t, "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir, ro := testdb.Fresh(t, `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/tmp/p1','p','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('h24-bot','p1','b1','claude','h24-bot-tok','t');
`)
	e := &h24Env{t: t, ro: ro, rec: &h24Rec{}}
	deps.Configure(deps.Deps{
		DB:      ro,
		DataDir: dir,
		UIToken: auth.Fixed(h24UIToken),
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			e.upstream = append(e.upstream, r.Method+" "+r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}),
	})
	t.Cleanup(deps.Reset)
	h24Wire(t, e.rec, core)
	resolver := auth.Resolver{DB: ro, UIToken: auth.Fixed(h24UIToken)}
	guard := func(h http.Handler) http.Handler {
		return auth.Middleware(resolver)(auth.Require(auth.User, auth.Bot)(h))
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/hosts/{name}/herdr-update", guard(serve(func(rt *Runtime) bool {
		return rt.Upgrade != nil
	}, postHerdrUpdate)))
	mux.Handle("POST /api/hosts/{name}/herdr-integration", guard(serve(func(rt *Runtime) bool {
		return rt.Integration != nil
	}, postHerdrIntegration)))
	e.handler = mux
	return e
}

type h24Reply struct {
	code     int
	body     string
	upstream []string
}

func (e *h24Env) post(path, body string, headers map[string]string) h24Reply {
	e.t.Helper()
	e.upstream = nil
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, r)
	return h24Reply{code: rec.Code, body: rec.Body.String(), upstream: e.upstream}
}

func h24Reason(t *testing.T, raw string) string {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("body not JSON: %v: %s", err, raw)
	}
	reason, _ := v["reason"].(string)
	return reason
}

var (
	h24Bots = map[string]string{"X-AM-Bot-Id": "h24-bot", "X-AM-Bot-Token": "h24-bot-tok"}
	h24User = map[string]string{"X-AM-Token": h24UIToken}
)

func TestH24BotCallersAreRefusedUiOnlyBeforeHerdrUpdateOrIntegrationRunsAnything(t *testing.T) {
	e := h24Setup(t)
	upd := e.post("/api/hosts/box1/herdr-update", `{"target_version":"1.2.3"}`, h24Bots)
	if upd.code != http.StatusForbidden || h24Reason(t, upd.body) != "ui_only" || len(upd.upstream) != 0 {
		t.Errorf("herdr-update as bot: want 403 ui_only and no forward, got %d %s forwarded=%v", upd.code, upd.body, upd.upstream)
	}
	if n := e.rec.count("upgrade.ops_for"); n != 0 {
		t.Errorf("herdr-update as bot must not reach the replacement, ops_for called %d times", n)
	}
	integ := e.post("/api/hosts/box1/herdr-integration", `{"name":"claude"}`, h24Bots)
	if integ.code != http.StatusForbidden || h24Reason(t, integ.body) != "ui_only" || len(integ.upstream) != 0 {
		t.Errorf("herdr-integration as bot: want 403 ui_only and no forward, got %d %s forwarded=%v", integ.code, integ.body, integ.upstream)
	}
	if n := e.rec.count("hosts.names"); n != 0 {
		t.Errorf("herdr-integration as bot must not reach the service, hosts.names called %d times", n)
	}
}

func TestH24UserCallersGetThroughAndEachReplacementRunsOnce(t *testing.T) {
	e := h24Setup(t)
	upd := e.post("/api/hosts/box1/herdr-update", `{"target_version":"1.2.3"}`, h24User)
	if upd.code == http.StatusForbidden || len(upd.upstream) != 0 {
		t.Errorf("herdr-update as user: want the handler reached, got %d %s forwarded=%v", upd.code, upd.body, upd.upstream)
	}
	if n := e.rec.count("upgrade.ops_for"); n != 1 {
		t.Errorf("herdr-update as user: the replacement must be called once, got %d", n)
	}
	integ := e.post("/api/hosts/box1/herdr-integration", `{"name":"claude"}`, h24User)
	if integ.code == http.StatusForbidden || len(integ.upstream) != 0 {
		t.Errorf("herdr-integration as user: want the handler reached, got %d %s forwarded=%v", integ.code, integ.body, integ.upstream)
	}
	if e.rec.count("hosts.names") == 0 {
		t.Errorf("herdr-integration as user: the service must be reached")
	}
}
