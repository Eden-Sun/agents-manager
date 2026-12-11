package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func init() {
	p2Groups["supervisor"] = []string{
		"PUT /api/supervisor/handoff",
		"POST /api/supervisor/inbox/{id}/ack",
		"POST /api/supervisor/ops-alerts",
		"PUT /api/supervisor/persona",
		"POST /api/supervisor/persona/adopt-embedded",
		"POST /api/supervisor/setup",
		"POST /api/supervisor/start",
		"POST /api/supervisor/stop",
		"POST /api/supervisor/fallback",
		"POST /api/supervisor/assignments",
		"POST /api/supervisor/assignments/{id}/review",
		"POST /api/supervisor/approvals",
		"POST /api/supervisor/approvals/{id}/decide",
		"POST /api/supervisor/leases/{resource}/acquire",
		"POST /api/supervisor/leases/{resource}/renew",
		"POST /api/supervisor/leases/{resource}/release",
	}
}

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
	if _, ok := c.rt.Maintenance.(supwire.Window); !ok {
		t.Errorf("rt.Maintenance = %T, want the real window reader", c.rt.Maintenance)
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
	if !slices.Equal(names, []string{"supervisor-health", "supervisor-runtime"}) {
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
	if w := send(http.MethodGet, "/api/supervisor", userHeader()); w.Code != http.StatusServiceUnavailable || *hits != 0 {
		t.Fatalf("an unported read must fail closed in Go, got %d %s hits=%d", w.Code, w.Body, *hits)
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

	shadow := shadowHandler(fstest.MapFS{"index.html": {Data: []byte("<html>")}}, func() bool { return true })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/supervisor/inbox", nil)
	req.Host = "127.0.0.1:7791"
	req.RemoteAddr = "127.0.0.1:40000"
	req.Header.Set("X-AM-Token", supUIToken)
	shadow.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != shadowUnwiredBody || *hits != 0 {
		t.Fatalf("the --shadow-db listener must stay isolated (W0 #2517), got %d %s hits=%d", rec.Code, rec.Body, *hits)
	}
}

func writeSupervisorConfig(t *testing.T, c *core, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(c.rt.RuntimeMeta.DataDir(), "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSupervisorThresholdsFollowTheConfigSupervisorSection(t *testing.T) {
	c := shadowCore(t, nil)
	if got, want := c.sup.w.Health.Thresholds(), supwire.DefaultThresholds(); got != want {
		t.Fatalf("without config thresholds = %+v, want defaults %+v", got, want)
	}
	writeSupervisorConfig(t, c, "[supervisor]\nhost_disconnected_secs = 11\nbot_stopped_secs = 22\nassignment_stalled_secs = 33\nnotify_max_attempts = 7\n")
	got := c.sup.w.Health.Thresholds()
	want := health.NewThresholds(11, 22, 33, 7, supwire.ApprovalStalledAfterSecs)
	if got != want {
		t.Fatalf("thresholds = %+v, want %+v", got, want)
	}
	if got, want := c.sup.w.ControllerConfig(), supervisorControllerCfg(config.SupervisorCfg{NotifyIntervalSecs: 600, NotifyAckDeadlineSecs: 1800, NotifyMaxAttempts: 7, AssignmentQueueWaitSecs: 1800}); got != want {
		t.Fatalf("controller config = %+v, want %+v", got, want)
	}
	writeSupervisorConfig(t, c, "[supervisor]\nnotify_max_attempts = 0\n")
	if got := c.sup.w.Health.Thresholds().NotifyMaxAttempts; got != 1 {
		t.Fatalf("notify_max_attempts = 0 must clamp to 1 like the sending path, got %d", got)
	}
}

func TestSupervisorControllerConfigMapsEveryControllerField(t *testing.T) {
	got := supervisorControllerCfg(config.SupervisorCfg{NotifyIntervalSecs: 1, NotifyAckDeadlineSecs: 2, NotifyMaxAttempts: 3, AssignmentQueueWaitSecs: 4})
	want := controller.Config{NotifyIntervalSecs: 1, NotifyAckDeadlineSecs: 2, NotifyMaxAttempts: 3, AssignmentQueueWaitSecs: 4}
	if got != want {
		t.Fatalf("controller config = %+v, want %+v", got, want)
	}
	if def := supervisorControllerCfg(config.DefaultSupervisorCfg()); def != supwire.DefaultSupervisorConfig() {
		t.Fatalf("defaults drifted: config %+v vs supwire %+v", def, supwire.DefaultSupervisorConfig())
	}
}

func TestSupervisorSettingsKeepTheLastReadableSectionWhenConfigBreaks(t *testing.T) {
	c := shadowCore(t, nil)
	s := c.sup.settings
	if got := s.get(); got != config.DefaultSupervisorCfg() {
		t.Fatalf("without config = %+v, want defaults", got)
	}
	writeSupervisorConfig(t, c, "[supervisor]\nnotify_interval_secs = 42\n")
	if got := s.get().NotifyIntervalSecs; got != 42 {
		t.Fatalf("notify_interval_secs = %d, want 42", got)
	}
	writeSupervisorConfig(t, c, "[supervisor\nnotify_interval_secs = 9\n")
	if got := s.get().NotifyIntervalSecs; got != 42 {
		t.Fatalf("a broken config must keep the last readable value, got %d", got)
	}
	if got := c.sup.w.Health.Thresholds(); got != supervisorThresholds(s.get()) {
		t.Fatalf("health must read the same settings, got %+v", got)
	}
	writeSupervisorConfig(t, c, "[supervisor]\nnotify_interval_secs = 43\n")
	if got := s.get().NotifyIntervalSecs; got != 43 {
		t.Fatalf("after the fix notify_interval_secs = %d, want 43", got)
	}
}

func TestSupervisorSettingsFallBackToDefaultsWhenConfigIsBrokenFromTheStart(t *testing.T) {
	c := shadowCore(t, nil)
	writeSupervisorConfig(t, c, "[supervisor\n")
	if got := c.sup.settings.get(); got != config.DefaultSupervisorCfg() {
		t.Fatalf("broken from the start = %+v, want defaults", got)
	}
	if got := c.sup.w.ControllerConfig(); got != supwire.DefaultSupervisorConfig() {
		t.Fatalf("controller config = %+v, want defaults", got)
	}
}

func TestSupervisorSettingsWarnOncePerDistinctConfigError(t *testing.T) {
	c := shadowCore(t, nil)
	var buf strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	count := func() int { return strings.Count(buf.String(), "kept the last readable") }
	writeSupervisorConfig(t, c, "[supervisor\n")
	for range 3 {
		c.sup.settings.get()
	}
	if got := count(); got != 1 {
		t.Fatalf("one broken config polled 3 times logged %d warnings, want 1", got)
	}
	writeSupervisorConfig(t, c, "[supervisor]\nnotify_interval_secs = 1\n")
	c.sup.settings.get()
	writeSupervisorConfig(t, c, "[supervisor\n")
	c.sup.settings.get()
	if got := count(); got != 2 {
		t.Fatalf("breaking the config again after a fix logged %d warnings in total, want 2", got)
	}
}
