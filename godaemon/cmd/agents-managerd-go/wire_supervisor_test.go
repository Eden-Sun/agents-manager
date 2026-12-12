package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const supUIToken = "ui-wire-supervisor-token"

var supervisorPorts = []string{
	"Maintenance", "SupervisorTurnOps", "SupervisorQuotaOps", "JudgeOps", "HostProbes",
	"LocalAccountView", "IncidentState", "BotLamp", "ControllerRuntime", "CandidateSwitch",
}

func supRouted(t *testing.T, c *core) (func(method, path string, h http.Header) *httptest.ResponseRecorder, *int) {
	t.Helper()
	hits := new(int)
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		*hits++
		w.WriteHeader(http.StatusTeapot)
	})
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.opts.dataDir, UIToken: auth.Fixed(supUIToken), Upstream: up,
		ServiceTokens: map[string]auth.Token{"daemon-swap": auth.Fixed("svc-secret")}})
	t.Cleanup(deps.Reset)
	handler := routes.Handler(http.NotFoundHandler())
	return func(method, path string, h http.Header) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		for k, vs := range h {
			r.Header[k] = vs
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}, hits
}

func userHeader() http.Header {
	h := http.Header{}
	h.Set("X-AM-Token", supUIToken)
	return h
}

func TestSupervisorPortsAreWiredInReplayModeAndNoLongerPending(t *testing.T) {
	c := shadowCore(t, nil)
	if c.sup.w == nil || c.sup.w.Loop.Turns != c.turns {
		t.Fatalf("supervisor wiring = %+v", c.sup)
	}
	got := map[string]any{
		"Maintenance": c.rt.Maintenance, "SupervisorTurnOps": c.rt.SupervisorTurnOps, "SupervisorQuotaOps": c.rt.SupervisorQuotaOps,
		"JudgeOps": c.rt.JudgeOps, "HostProbes": c.rt.HostProbes, "LocalAccountView": c.rt.LocalAccountView,
		"IncidentState": c.rt.IncidentState, "BotLamp": c.rt.BotLamp, "ControllerRuntime": c.rt.ControllerRuntime, "CandidateSwitch": c.rt.CandidateSwitch,
	}
	for _, name := range supervisorPorts {
		p, ok := got[name]
		if !ok || p == nil {
			t.Errorf("rt.%s is not wired", name)
			continue
		}
		if m, ok := p.(ports.ModeMarker); !ok || m.PortMode() != ports.ModeReplay {
			t.Errorf("rt.%s must be a replay-mode port", name)
		}
		if owner, pending := pendingPorts[name]; pending {
			t.Errorf("rt.%s is wired but still listed in pendingPorts (%s)", name, owner)
		}
	}
	gate, ok := c.rt.Maintenance.(herdrSendGate)
	if !ok || gate.registry != c.hostUp.registry {
		t.Fatalf("rt.Maintenance = %T, want the herdr update gate over the one registry", c.rt.Maintenance)
	}
	if _, ok := gate.MaintenancePort.(supwire.Window); !ok {
		t.Errorf("behind the gate = %T, want the real window reader", gate.MaintenancePort)
	}
	if _, ok := c.sup.w.FailureInbox().(intents.SupervisorInbox); !ok {
		t.Errorf("intent failures must land in the supervisor inbox, got %T", c.sup.w.FailureInbox())
	}
}

func TestSupervisorLoopsAndRecoveryStepsAreRegisteredUnderTheirKnownNames(t *testing.T) {
	c := shadowCore(t, nil)
	var names []string
	for _, l := range c.loops {
		if knownLoops[l.name] == "W3" {
			names = append(names, l.name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"deploy-wait-ticker", "supervisor-health", "supervisor-runtime"}) {
		t.Fatalf("W3 loops = %v", names)
	}
	orders := map[string]int{}
	for _, s := range c.recover {
		orders[s.name] = s.order
	}
	if orders[supwire.StepCLIRefresh] != 190 || orders[supwire.StepReleaseRestart] != 200 {
		t.Fatalf("recover steps = %v", orders)
	}
}

func TestSupervisorLoopsStartUnderShadowRunAndJoinOnShutdown(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	if err := c.start(context.Background()); err != nil {
		t.Fatalf("shadow-run must boot with the supervisor recovery steps: %v", err)
	}
	if !c.state.Startup.IsReady() {
		t.Fatal("shadow-run must be ready once the recovery steps pass")
	}
	if running := c.state.Background.Unfinished(); !slices.Contains(running, "supervisor-health") {
		t.Fatalf("running loops = %v", running)
	}
	if left := c.shutdown(nil); len(left) != 0 {
		t.Fatalf("shutdown left %v running", left)
	}
}

func TestSupervisorRouteGroupOffGoesToRustAndOnIsServedByGo(t *testing.T) {
	c := shadowCore(t, nil)
	send, hits := supRouted(t, c)
	t.Setenv(deps.P2GroupsEnv, "")
	if w := send(http.MethodGet, "/api/supervisor/inbox", userHeader()); w.Code != http.StatusTeapot || *hits != 1 {
		t.Fatalf("group off = %d hits=%d, want Rust (418)", w.Code, *hits)
	}
	t.Setenv(deps.P2GroupsEnv, "supervisor")
	*hits = 0
	w := send(http.MethodGet, "/api/supervisor/inbox", userHeader())
	if w.Code != http.StatusOK || *hits != 0 {
		t.Fatalf("group on = %d %s hits=%d, want Go", w.Code, w.Body, *hits)
	}
	if w := send(http.MethodGet, "/api/supervisor", userHeader()); w.Code != http.StatusOK || *hits != 0 {
		t.Fatalf("wired supervisor read must be served by Go, got %d %s hits=%d", w.Code, w.Body, *hits)
	}
	d := *deps.Current()
	d.ServiceTokens = map[string]auth.Token{"daemon-swap": auth.Fixed("svc-secret"), "herdr-upgrade": auth.Fixed("fake-upgrade-token")}
	deps.Configure(d)
	wrongService := http.Header{"X-Am-Service-Id": {"herdr-upgrade"}, "X-Am-Service-Token": {"fake-upgrade-token"}}
	if w := send(http.MethodGet, "/api/supervisor", wrongService); w.Code != http.StatusForbidden || *hits != 0 {
		t.Fatalf("unauthorized service = %d %s hits=%d", w.Code, w.Body, *hits)
	}
	for name, header := range map[string]http.Header{
		"missing":         {},
		"invalid service": {"X-Am-Service-Id": {"daemon-swap"}, "X-Am-Service-Token": {"fake-wrong-token"}},
	} {
		if w := send(http.MethodGet, "/api/supervisor", header); w.Code != http.StatusUnauthorized || *hits != 0 {
			t.Fatalf("%s credentials = %d %s hits=%d", name, w.Code, w.Body, *hits)
		}
	}
	wired := c.sup.w.APIRuntime()
	missing := wired
	missing.Status = nil
	supapi.Configure(missing)
	t.Cleanup(func() { supapi.Configure(wired) })
	if w := send(http.MethodGet, "/api/supervisor", userHeader()); w.Code != http.StatusServiceUnavailable || *hits != 0 {
		t.Fatalf("a read without status must fail closed in Go, got %d %s hits=%d", w.Code, w.Body, *hits)
	}
}

func TestSupervisorServicePrincipalPassesAccessOnItsScopedRoute(t *testing.T) {
	c := shadowCore(t, nil)
	send, hits := supRouted(t, c)
	t.Setenv(deps.P2GroupsEnv, "supervisor")
	svc := http.Header{}
	svc.Set("X-AM-Service-Id", "daemon-swap")
	svc.Set("X-AM-Service-Token", "svc-secret")
	if w := send(http.MethodGet, "/api/supervisor/maintenance/safety", svc); w.Code != http.StatusOK {
		t.Fatalf("service maintenance safety = %d %s", w.Code, w.Body)
	}
	if w := send(http.MethodPost, "/api/supervisor/ops-alerts", svc); w.Code != http.StatusForbidden {
		t.Fatalf("service ops alert = %d %s, want the service scope refusal", w.Code, w.Body)
	}
	if *hits != 0 {
		t.Fatalf("Go-owned requests reached Rust %d times", *hits)
	}
}

func TestSupervisorShutdownHandsTheRoutesBackToRust(t *testing.T) {
	c := shadowCore(t, nil)
	send, hits := supRouted(t, c)
	t.Setenv(deps.P2GroupsEnv, "supervisor")
	if w := send(http.MethodGet, "/api/supervisor/inbox", userHeader()); w.Code != http.StatusOK {
		t.Fatalf("before shutdown = %d %s", w.Code, w.Body)
	}
	c.shutdown(nil)
	if w := send(http.MethodGet, "/api/supervisor/build-inputs", userHeader()); w.Code != http.StatusTeapot || *hits != 1 {
		t.Fatalf("after shutdown = %d hits=%d, want Rust", w.Code, *hits)
	}
}

func TestSupervisorHealthKeepsHostAndGuardIncidentsUntilAReadableSourceShowsThemGone(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	watched := map[string]string{health.KindHostDisconnected: "m4p", health.KindRemoteGuardPending: "m4p/bot-1"}
	for kind, resource := range watched {
		if _, _, err := health.OpenIncident(ctx, c.store, kind, resource, "degraded", map[string]any{}, false); err != nil {
			t.Fatal(err)
		}
	}
	open := func() []string {
		t.Helper()
		incs, err := health.OpenIncidents(ctx, c.store)
		if err != nil {
			t.Fatal(err)
		}
		var kinds []string
		for _, inc := range incs {
			if watched[inc.Kind] != "" {
				kinds = append(kinds, inc.Kind)
			}
		}
		slices.Sort(kinds)
		return kinds
	}
	both := []string{health.KindHostDisconnected, health.KindRemoteGuardPending}
	slices.Sort(both)
	hl := c.sup.w.Health
	if hl.Hosts == nil || hl.Guards == nil {
		t.Fatal("the hosts wiring supplies the host list and guard pending sources")
	}
	wiredHosts, wiredGuards := hl.Hosts, hl.Guards
	hl.Hosts, hl.Guards = nil, nil

	hl.Pass(ctx)
	if got := open(); !slices.Equal(got, both) {
		t.Fatalf("with no host or guard source wired the incidents must stay open, got %v", got)
	}

	hl.Hosts = func(context.Context) ([]health.HostLink, error) { return nil, errors.New("hosts unreadable") }
	hl.Guards = func(context.Context) ([]health.GuardPending, error) { return nil, errors.New("guards unreadable") }
	hl.Pass(ctx)
	if got := open(); !slices.Equal(got, both) {
		t.Fatalf("an unreadable source must not resolve its incidents, got %v", got)
	}

	hl.Hosts = func(context.Context) ([]health.HostLink, error) {
		return []health.HostLink{{Name: "m4p", Connected: true}}, nil
	}
	hl.Pass(ctx)
	if got := open(); !slices.Equal(got, []string{health.KindRemoteGuardPending}) {
		t.Fatalf("a readable host list without the outage resolves only the host incident, got %v", got)
	}

	hl.Guards = func(context.Context) ([]health.GuardPending, error) { return []health.GuardPending{}, nil }
	hl.Pass(ctx)
	if got := open(); len(got) != 0 {
		t.Fatalf("a valid empty guard snapshot resolves the guard incident, got %v", got)
	}

	for kind, resource := range watched {
		if _, _, err := health.OpenIncident(ctx, c.store, kind, resource, "degraded", map[string]any{}, false); err != nil {
			t.Fatal(err)
		}
	}
	hl.Hosts, hl.Guards = wiredHosts, wiredGuards
	hl.Pass(ctx)
	if got := open(); len(got) != 0 {
		t.Fatalf("the hosts wiring's readable sources have no m4p outage or pending guard, got %v", got)
	}
}

func TestSupervisorInboxIsReadFromTheShadowDBOnlyBehindTheRouteGroupAndTheShadowListenerStaysIsolated(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	if _, _, err := supervisorinbox.PushInbox(ctx, c.store, "w3-shadow-probe", "ops_alert", nil, nil, nil, map[string]any{"probe": "w3-shadow-row"}); err != nil {
		t.Fatal(err)
	}
	send, hits := supRouted(t, c)
	t.Setenv(deps.P2GroupsEnv, "supervisor")
	w := send(http.MethodGet, "/api/supervisor/inbox", userHeader())
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "w3-shadow-row") || *hits != 0 {
		t.Fatalf("group on = %d %s hits=%d, want the shadow DB row served by Go", w.Code, w.Body, *hits)
	}

	deps.Configure(deps.Deps{Upstream: shadowReject(), Standalone: true})
	shadow := shadowHandler(fstest.MapFS{"index.html": {Data: []byte("<html>")}}, func() bool { return true })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/supervisor/inbox", nil)
	req.Host = "127.0.0.1:7791"
	req.RemoteAddr = "127.0.0.1:40000"
	req.Header.Set("X-AM-Token", supUIToken)
	shadow.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), shadowNoUpstream) || *hits != 0 {
		t.Fatalf("the --shadow-db listener must stay isolated (W0 #2517), got %d %s hits=%d", rec.Code, rec.Body, *hits)
	}
}
