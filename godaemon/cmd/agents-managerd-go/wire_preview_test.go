package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apipreview "github.com/Eden-Sun/agents-manager/godaemon/internal/api/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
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
	w := httptest.NewRecorder()
	c.preview.proxy.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("the preview proxy must refuse every request, got %d", w.Code)
	}
}

func TestPreviewTicketRouteIsServedByTheWiredServiceWhenItsGroupIsOpen(t *testing.T) {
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
	code, seen := do("preview", route, p2Token)
	if code == http.StatusTeapot {
		t.Fatalf("group open: Go must answer, got %d %v", code, seen)
	}
	for _, s := range seen {
		if strings.HasSuffix(s, "/preview/ticket") {
			t.Fatalf("group open: the write must not reach Rust: %v", seen)
		}
	}
	c.shutdown(nil)
	if apipreview.Current() != nil {
		t.Fatal("shutdown must take the preview service off the route")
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
