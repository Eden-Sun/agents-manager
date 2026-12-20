package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostchain"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostherdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/agyinstall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrintegration"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrupgrade"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/updatechain"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type hdWire struct {
	mu    sync.Mutex
	calls []string
}

func (w *hdWire) add(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, name)
}

func (w *hdWire) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := slices.Clone(w.calls)
	w.calls = nil
	return out
}

type hdUpdates struct{ w *hdWire }

func (u hdUpdates) Start(_ context.Context, _ http.Header, _ string, _, _ *string, _ cliupdate.Runner) (map[string]any, error) {
	u.w.add("cli-update.start")
	return map[string]any{"update_id": "u1"}, nil
}

type hdRunner struct{ cliupdate.Runner }

type hdAgy struct{ w *hdWire }

func (a hdAgy) Install(_ context.Context, _ string) (agyinstall.Installed, error) {
	a.w.add("agy.install")
	return agyinstall.Installed{}, nil
}

type hdChains struct{ w *hdWire }

func (c hdChains) Start(_ context.Context, _ http.Header, _ []updatechain.InstallIn) (map[string]any, error) {
	c.w.add("update-chain.start")
	return map[string]any{"chain_id": "c1"}, nil
}

type hdBulk struct{ w *hdWire }

func (b hdBulk) Spawn(_ context.Context) (map[string]any, error) {
	b.w.add("restart-idle.spawn")
	return map[string]any{"planned": 0}, nil
}

type hdHosts struct{ w *hdWire }

func (h hdHosts) IsSharedHost(_ context.Context, _ string) bool {
	h.w.add("hosts.is_shared")
	return false
}

func (h hdHosts) SessionForHost(_ string) (string, bool) {
	h.w.add("hosts.session")
	return "", false
}

func (h hdHosts) Names() []string {
	h.w.add("hosts.names")
	return []string{"box1"}
}

func (h hdHosts) Connected(_ string) bool { return true }

type hdWindows struct{ w *hdWire }

func (x hdWindows) OpenAs(_ context.Context, _ int64, _, _ string) (*herdrupgrade.Window, error) {
	x.w.add("upgrade.window_open")
	return nil, nil
}

func (x hdWindows) CloseAs(_ context.Context, _ herdrupgrade.Window, _ string, _ *string) ([]string, error) {
	x.w.add("upgrade.window_close")
	return nil, nil
}

type hdUpstream struct {
	herdrupgrade.Upstream
	w *hdWire
}

func (u hdUpstream) BehindTargetForHost(_, _ string) (string, bool) {
	u.w.add("upgrade.behind")
	return "", false
}

type hdBotsStub struct{ herdrupgrade.Bots }

type hdPingStub struct{ herdrupgrade.Pinger }

type hdTools struct{}

func (hdTools) Snapshot(_ string) (tools.HostTools, bool) { return tools.HostTools{}, false }

type hdIntegrationOps struct{ w *hdWire }

func (o hdIntegrationOps) Status(_ context.Context, _ string) (string, error) {
	o.w.add("integration.status")
	return "", nil
}

func (o hdIntegrationOps) Install(_ context.Context, _, _ string) (string, error) {
	o.w.add("integration.install")
	return "", nil
}

func hdWiring(t *testing.T, w *hdWire, store *db.CoreStore) {
	t.Helper()
	upgradeOps := func(_ context.Context, _ string) (herdrupgrade.Ops, bool) {
		w.add("upgrade.ops_for")
		return nil, false
	}
	up, err := herdrupgrade.New(herdrupgrade.Deps{
		Store:          store,
		Registry:       herdrupgrade.NewRegistry(),
		Windows:        hdWindows{w},
		Hosts:          hdHosts{w},
		Upstream:       hdUpstream{w: w},
		OpsFor:         upgradeOps,
		Bots:           hdBotsStub{},
		Ping:           hdPingStub{},
		RefreshVersion: func(context.Context, string) {},
		Emit:           func(context.Context, string, any) error { w.add("emit"); return nil },
		Tasks:          &portstest.FakeBgTasks{},
		Clock:          portstest.NewFakeClock(0),
		DataDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	integ, err := herdrintegration.New(herdrintegration.Deps{
		Hosts: hdHosts{w},
		Tools: hdTools{},
		Ops:   hdIntegrationOps{w},
		Emit:  func(context.Context, string, any) error { w.add("emit"); return nil },
		Clock: portstest.NewFakeClock(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hostupdate.Configure(hostupdate.Runtime{
		Updates:      hdUpdates{w},
		Runner:       hdRunner{},
		ClearAttempt: func(_ context.Context, _, _ string) { w.add("clear_attempt") },
	}); err != nil {
		t.Fatal(err)
	}
	hostherdr.Configure(hostherdr.Runtime{Upgrade: up, Integration: integ})
	if err := hostchain.Configure(hostchain.Runtime{
		Agy:           hdAgy{w},
		Chains:        hdChains{w},
		Bulk:          hdBulk{w},
		ClearAttempt:  func(_ context.Context, _, _ string) { w.add("clear_attempt") },
		NoteInstalled: func(_ context.Context, _, _, _ string) { w.add("note_installed") },
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		hostupdate.Reset()
		hostherdr.Reset()
		hostchain.Reset()
	})
}

const hdWiredToken = "ui-hostdeny-wired-token"

type hdEnv struct {
	t        *testing.T
	handler  http.Handler
	w        *hdWire
	ro       *sql.DB
	roots    []string
	upstream []string
}

func hdSetup(t *testing.T) *hdEnv {
	t.Helper()
	core, _ := testdb.ShadowStore(t, "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir, ro := testdb.Fresh(t, `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/tmp/p1','p','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','tok1','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b2','p1','b2','claude','tok2','t');
INSERT INTO supervisors(id,bot_id,created_at,updated_at) VALUES('AGM','b2','t','t');
`)
	e := &hdEnv{t: t, ro: ro, roots: []string{home, dir}}
	deps.Configure(deps.Deps{
		DB:            ro,
		DataDir:       dir,
		UIToken:       auth.Fixed(hdWiredToken),
		ServiceTokens: map[string]auth.Token{hostDenySvcID: auth.Fixed(hostDenySvcTok)},
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/healthz" {
				w.WriteHeader(http.StatusOK)
				return
			}
			e.upstream = append(e.upstream, r.Method+" "+r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}),
	})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, strings.Join(hostDenyGroups, ","))
	e.w = &hdWire{}
	hdWiring(t, e.w, core)
	e.handler = routes.Handler(http.NotFoundHandler())
	return e
}

type hdReply struct {
	code     int
	body     string
	upstream []string
	calls    []string
}

func (e *hdEnv) send(route, body string, headers map[string]string) hdReply {
	e.t.Helper()
	e.upstream = nil
	e.w.take()
	method, path := hostDenyTarget(route)
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, r)
	calls := e.w.take()
	if strings.Contains(route, "cli-update") {
		calls = slices.DeleteFunc(calls, func(c string) bool { return c == "clear_attempt" })
	}
	return hdReply{code: rec.Code, body: rec.Body.String(), upstream: e.upstream, calls: calls}
}

func (e *hdEnv) state() string {
	e.t.Helper()
	return hostDenyState(e.t, e.ro, e.roots...)
}

var (
	hdBot     = map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": "tok1"}
	hdAGM     = map[string]string{"X-AM-Bot-Id": "b2", "X-AM-Bot-Token": "tok2"}
	hdService = map[string]string{"X-AM-Service-Id": hostDenySvcID, "X-AM-Service-Token": hostDenySvcTok}
	hdUser    = map[string]string{"X-AM-Token": hdWiredToken}
)

var hdWiredRoutes = []struct{ route, body string }{
	{"POST /api/hosts/{name}/cli-update", `{"kind":"claude","target_version":"1.2.3"}`},
	{"POST /api/hosts/{name}/herdr-update", `{"target_version":"1.2.3"}`},
	{"POST /api/hosts/{name}/herdr-integration", `{"name":"claude"}`},
	{"POST /api/update-chain", `{"installs":[{"host":"box1","kind":"claude","target_version":"1.2.3"}]}`},
}

func hdBodyJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("body not JSON: %v: %s", err, raw)
	}
	return v
}

func TestHostUpdateRoutesRefuseBotAndServiceBeforeAnySideEffectWhenWired(t *testing.T) {
	e := hdSetup(t)
	for _, c := range hdWiredRoutes {
		before := e.state()
		bot := e.send(c.route, c.body, hdBot)
		if bot.code != http.StatusForbidden || hdBodyJSON(t, bot.body)["reason"] != "ui_only" {
			t.Errorf("%s as bot: want 403 reason ui_only, got %d %s", c.route, bot.code, bot.body)
		}
		if len(bot.upstream) != 0 {
			t.Errorf("%s as bot must be refused by Go, but went to Rust: %v", c.route, bot.upstream)
		}
		if len(bot.calls) != 0 {
			t.Errorf("%s as bot reached a replacement: %v", c.route, bot.calls)
		}
		if e.state() != before {
			t.Errorf("%s as bot changed the DB or files", c.route)
		}

		svc := e.send(c.route, c.body, hdService)
		if svc.code != http.StatusForbidden || svc.body != `{"error":"service scope denied","service":"daemon-swap"}` {
			t.Errorf("%s as service: want the Rust service-scope refusal, got %d %s", c.route, svc.code, svc.body)
		}
		if len(svc.upstream) != 0 || len(svc.calls) != 0 {
			t.Errorf("%s as service: forwarded=%v replacement calls=%v", c.route, svc.upstream, svc.calls)
		}
		if e.state() != before {
			t.Errorf("%s as service changed the DB or files", c.route)
		}
	}
}

func TestHostUpdateRoutesParseTheBodyBeforeRefusingABot(t *testing.T) {
	e := hdSetup(t)
	for _, c := range hdWiredRoutes {
		before := e.state()
		r := e.send(c.route, `{"kind":`, hdBot)
		if r.code != http.StatusBadRequest || !strings.Contains(r.body, "Failed to parse the request body as JSON") {
			t.Errorf("%s as bot with a broken body: want the body error 400 first, got %d %s", c.route, r.code, r.body)
		}
		if len(r.upstream) != 0 || len(r.calls) != 0 {
			t.Errorf("%s as bot with a broken body: forwarded=%v replacement calls=%v", c.route, r.upstream, r.calls)
		}
		if e.state() != before {
			t.Errorf("%s as bot with a broken body changed the DB or files", c.route)
		}
	}
}

func TestHostUpdateRoutesLetTheUserThroughAndCallTheReplacementOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("CLI update answers unsupported_on_windows on Windows (WP7a); the user-through path does not exist there")
	}
	e := hdSetup(t)
	cli := e.send(hostDenyRoutesCLI, hdWiredRoutes[0].body, hdUser)
	if cli.code != http.StatusAccepted || len(cli.upstream) != 0 || !hdExactlyOnce(cli.calls, "cli-update.start") {
		t.Errorf("cli-update as user: want 202 and one start, got %d %s calls=%v forwarded=%v", cli.code, cli.body, cli.calls, cli.upstream)
	}
	herdr := e.send(hostDenyRoutesHerdrUpdate, hdWiredRoutes[1].body, hdUser)
	if herdr.code == http.StatusForbidden || len(herdr.upstream) != 0 || !hdExactlyOnce(herdr.calls, "upgrade.ops_for") {
		t.Errorf("herdr-update as user: want the handler reached once, got %d %s calls=%v forwarded=%v", herdr.code, herdr.body, herdr.calls, herdr.upstream)
	}
	integ := e.send(hostDenyRoutesHerdrIntegration, hdWiredRoutes[2].body, hdUser)
	if integ.code == http.StatusForbidden || len(integ.upstream) != 0 || !slices.Contains(integ.calls, "hosts.names") {
		t.Errorf("herdr-integration as user: want the handler reached, got %d %s calls=%v forwarded=%v", integ.code, integ.body, integ.calls, integ.upstream)
	}
	chain := e.send(hostDenyRoutesUpdateChain, hdWiredRoutes[3].body, hdUser)
	if chain.code != http.StatusAccepted || len(chain.upstream) != 0 || !hdExactlyOnce(chain.calls, "update-chain.start") {
		t.Errorf("update-chain as user: want 202 and one start, got %d %s calls=%v forwarded=%v", chain.code, chain.body, chain.calls, chain.upstream)
	}
}

func TestRestartIdleRefusesOrdinaryBotAndServiceAndAdmitsUserAndAGM(t *testing.T) {
	const route = "POST /api/bots/restart-idle"
	e := hdSetup(t)
	bot := e.send(route, "", hdBot)
	if bot.code != http.StatusForbidden || hdBodyJSON(t, bot.body)["reason"] != "user_only" || len(bot.upstream) != 0 || len(bot.calls) != 0 {
		t.Errorf("restart-idle as an ordinary bot: want 403 user_only with nothing run, got %d %s calls=%v forwarded=%v", bot.code, bot.body, bot.calls, bot.upstream)
	}
	svc := e.send(route, "", hdService)
	if svc.code != http.StatusForbidden || svc.body != `{"error":"service scope denied","service":"daemon-swap"}` || len(svc.upstream) != 0 || len(svc.calls) != 0 {
		t.Errorf("restart-idle as a service: want the Rust service-scope refusal, got %d %s calls=%v forwarded=%v", svc.code, svc.body, svc.calls, svc.upstream)
	}
	user := e.send(route, "", hdUser)
	if user.code != http.StatusAccepted || len(user.upstream) != 0 || !hdExactlyOnce(user.calls, "restart-idle.spawn") {
		t.Errorf("restart-idle as user: want 202 and one spawn, got %d %s calls=%v forwarded=%v", user.code, user.body, user.calls, user.upstream)
	}
	agm := e.send(route, "", hdAGM)
	if agm.code != http.StatusAccepted || len(agm.upstream) != 0 || !hdExactlyOnce(agm.calls, "restart-idle.spawn") {
		t.Errorf("restart-idle as the AGM patrol bot: want 202 and one spawn, got %d %s calls=%v forwarded=%v", agm.code, agm.body, agm.calls, agm.upstream)
	}
}

func hdExactlyOnce(calls []string, name string) bool {
	n := 0
	for _, c := range calls {
		if c == name {
			n++
		}
	}
	return n == 1
}

const (
	hostDenyRoutesCLI              = "POST /api/hosts/{name}/cli-update"
	hostDenyRoutesHerdrUpdate      = "POST /api/hosts/{name}/herdr-update"
	hostDenyRoutesHerdrIntegration = "POST /api/hosts/{name}/herdr-integration"
	hostDenyRoutesUpdateChain      = "POST /api/update-chain"
)
