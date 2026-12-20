package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	apipreview "github.com/Eden-Sun/agents-manager/godaemon/internal/api/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestPreviewEventsLandOnTheCoreBus(t *testing.T) {
	c := shadowCore(t, nil)
	rx := c.bus.Subscribe()
	defer rx.Close()
	c.preview.events.Emit(wireCtx, "preview_changed", map[string]any{"bot_id": "b1"})
	wait, stop := context.WithTimeout(wireCtx, 2*time.Second)
	defer stop()
	ev, err := rx.Recv(wait)
	if err != nil || ev.Kind != "preview_changed" || !strings.Contains(string(ev.Data()), `"bot_id":"b1"`) {
		t.Fatalf("%+v %v", ev, err)
	}
}

func TestPreviewEnvsRefuseUnknownSessionsAndNeverLeaveTheShadow(t *testing.T) {
	c := shadowCore(t, nil)
	if _, err := c.preview.envs.ForRun(wireCtx, db.Run{ID: "r1"}); err == nil {
		t.Fatal("with no host runtime the run session is unknown")
	}
	if _, ok := c.preview.envs.ForBot(wireCtx, "b1"); ok {
		t.Fatal("with no host runtime the bot session is unknown")
	}
	if alive := c.preview.envs.Fallback().PaneAlive(wireCtx, "p1"); alive != nil {
		t.Fatalf("the replay herdr has nothing recorded, so the answer is unknown, got %v", *alive)
	}
	if s := c.preview.envs.Remote("m4p").PortState(wireCtx, 5173); s != nil {
		t.Fatal("an unconnected remote host is unknown")
	}
	if c.preview.settings.AllowLAN() {
		t.Fatal("external access is closed until W6 wires it")
	}
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("nothing may reach out, got %d calls", n)
	}
}

func TestPreviewProxyIsClosedUntilExternalAccessIsWired(t *testing.T) {
	c := shadowCore(t, nil)
	wired := c.preview.sources.access
	c.preview.sources.access = nil
	w := httptest.NewRecorder()
	c.preview.proxy.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"reason":"not_wired"`) {
		t.Fatalf("the preview proxy must refuse every request, got %d", w.Code)
	}
	c.preview.sources.access = wired
	w = httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://agm.example/", nil)
	r.RemoteAddr = "100.64.0.9:44321"
	c.preview.proxy.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || w.Body.String() != `{"error":"external_access_disabled"}`+"\n" {
		t.Fatalf("external access wired and closed: the Rust answer is 403 external_access_disabled, got %d %q", w.Code, w.Body.String())
	}
}

func TestPreviewTicketRouteIsServedByTheWiredServiceWhenItsGroupIsOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("preview answers unsupported_on_windows on Windows (WP7a)")
	}
	c := shadowCore(t, nil)
	do, _ := p2Setup(t)
	a := apipreview.Current()
	if a == nil || a.Service != c.preview.service || a.Proxy != c.preview.proxy {
		t.Fatal("the ticket route must use the core's preview service and proxy")
	}
	const route = "POST /api/bots/{id}/preview/ticket"
	if code, seen := do("", route, p2Token); !forwardedOnly(route, code, seen) {
		t.Fatalf("group closed: must be forwarded untouched, got %d %v", code, seen)
	}
	deps.Configure(deps.Deps{DB: deps.Current().DB, UIToken: auth.Fixed(p2Token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/healthz" {
			t.Fatalf("unexpected upstream path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})})
	t.Setenv(deps.P2GroupsEnv, "preview")
	ticket := func() (int, string) {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/bots/b1/preview/ticket", nil)
		r.Header.Set("X-AM-Token", p2Token)
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if code, body := ticket(); code != http.StatusConflict || !strings.Contains(body, "preview_not_running") {
		t.Fatalf("a wired service with no preview row answers like Rust's not_running: %d %s", code, body)
	}
	wireExec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/w','p','m4p','t')")
	wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','tok','t')")
	wireExec(t, c, "INSERT INTO bot_previews (bot_id, host, port, dir, status, started_at, updated_at, source) VALUES ('b1','m4p',5173,'/w','running','t','t','attached')")
	wire := func(skip string) {
		c.preview.sources = previewSources{}
		c.rt.HostRuntime = nil
		if skip != "external access" {
			c.preview.sources.access = struct{ preview.ExternalAccess }{}
		}
		if skip != "preview tunnels" {
			c.preview.sources.tunnels = struct{ preview.TunnelOps }{}
		}
		if skip != "preview settings" {
			c.preview.sources.cfg = func(context.Context) preview.PreviewCfg { return preview.PreviewCfg{} }
		}
		if skip != "host runtime" {
			c.rt.HostRuntime = struct{ ports.HostRuntime }{}
		}
		if skip != "process probe" {
			c.preview.sources.probe = struct{ preview.LocalProbe }{}
		}
	}
	for _, missing := range []string{"external access", "preview tunnels", "preview settings", "host runtime", "process probe"} {
		wire(missing)
		if code, body := ticket(); code != http.StatusServiceUnavailable || !strings.Contains(body, `"reason":"not_wired"`) || !strings.Contains(body, `"what":"`+missing+`"`) {
			t.Fatalf("only %s missing: a running remote preview must not be ticketed, got %d %s", missing, code, body)
		}
	}
	wire("")
	if code, body := ticket(); code != http.StatusConflict || !strings.Contains(body, "preview_not_running") {
		t.Fatalf("every source wired, no forward registered in shadow: %d %s", code, body)
	}
	c.shutdown(nil)
	if apipreview.Current() != nil {
		t.Fatal("shutdown must take the preview service off the route")
	}
}

func TestPreviewWireFailureInstallsNothing(t *testing.T) {
	c := shadowCore(t, nil)
	apipreview.Reset(apipreview.Current())
	if apipreview.Current() != nil {
		t.Fatal("precondition: nothing installed")
	}
	store, sources := c.store, c.preview.sources
	defer func() {
		c.store = store
		c.preview.sources = sources
	}()
	c.store = nil
	if err := wirePreview(c); err == nil {
		t.Fatal("wirePreview must fail with no store")
	}
	if apipreview.Current() != nil {
		t.Fatal("a failed wirePreview must leave nothing installed")
	}
}

func TestPreviewRecoveryStepSitsInItsSlot(t *testing.T) {
	c := shadowCore(t, nil)
	for _, s := range c.recover {
		if s.name == "preview reconcile_all" {
			if s.order != 180 {
				t.Fatalf("order = %d", s.order)
			}
			if err := s.run(wireCtx); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("preview reconcile_all is not registered")
}
