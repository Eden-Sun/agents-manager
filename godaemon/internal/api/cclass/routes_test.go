package cclass

import (
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type routeCase struct {
	method, path, body string
}

var userOnlyRoutes = []routeCase{
	{http.MethodPut, "/api/settings/time-zone", `{"time_zone":"Asia/Tokyo"}`},
	{http.MethodGet, "/api/settings/auto-update", ""},
	{http.MethodPut, "/api/settings/auto-update", `{"codex":true}`},
	{http.MethodGet, "/api/settings/turbo", ""},
	{http.MethodPut, "/api/settings/turbo", `{"enabled":true}`},
	{http.MethodGet, "/api/settings/dangerous-rm", ""},
	{http.MethodPut, "/api/settings/dangerous-rm", `{"auto_approve":true}`},
	{http.MethodGet, "/api/settings/external-access", ""},
	{http.MethodPut, "/api/settings/external-access", `{"enabled":false}`},
	{http.MethodPost, "/api/bots/update-restart", `{"bot_ids":[]}`},
	{http.MethodDelete, "/api/bots/update-restart", `{"bot_ids":[]}`},
}

var agmRoutes = []routeCase{
	{http.MethodPost, "/api/order", `{"primary":[]}`},
}

func (e *env) agmRole() http.Header {
	e.t.Helper()
	id := e.bot("agm")
	s := e.rt.Store
	if _, err := store.GetOrInit(e.ctx, s); err != nil {
		e.t.Fatal(err)
	}
	if err := store.SetEnv(e.ctx, s, id, "p1", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	if err := store.SetRoleEnv(e.ctx, s, store.RolePatrol, id, "p1", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	return botHeaders(id, "agm-tok")
}

func TestAPlainBotIsRefusedOnEveryUserOnlyOrAgmRoute(t *testing.T) {
	e := newEnv(t)
	e.routed()
	plain := e.bot("plain")
	for _, c := range append(append([]routeCase{}, userOnlyRoutes...), agmRoutes...) {
		w := send(c.method, c.path, c.body, botHeaders(plain, "plain-tok"))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s by a plain bot = %d %s, want 403", c.method, c.path, w.Code, w.Body)
		}
	}
	if w := send(http.MethodGet, "/api/settings/time-zone", "", botHeaders(plain, "plain-tok")); w.Code != http.StatusOK {
		t.Fatalf("bots may read the time zone: %d %s", w.Code, w.Body)
	}
}

func TestARequestWithoutIdentityIsRefused(t *testing.T) {
	e := newEnv(t)
	e.routed()
	all := append(append([]routeCase{{http.MethodGet, "/api/settings/time-zone", ""}}, userOnlyRoutes...), agmRoutes...)
	for _, c := range all {
		if w := send(c.method, c.path, c.body, nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s anonymous = %d, want 401", c.method, c.path, w.Code)
		}
		if w := send(c.method, c.path, c.body, botHeaders("ghost", "nope")); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unknown bot = %d, want 401", c.method, c.path, w.Code)
		}
	}
}

func TestTheUserAndAnAgmRoleReachTheGoHandlers(t *testing.T) {
	e := newEnv(t)
	agm := e.agmRole()
	e.routed()
	for _, h := range []http.Header{userHeaders(), agm} {
		if w := send(http.MethodPost, "/api/order", `{"primary":[]}`, h); w.Code != http.StatusOK {
			t.Fatalf("order = %d %s", w.Code, w.Body)
		}
	}
	if w := send(http.MethodGet, "/api/settings/auto-update", "", userHeaders()); w.Code != http.StatusOK || w.Body.String() != `{"claude":false,"codex":false,"agy":false,"grok":false}` {
		t.Fatalf("auto-update = %d %s", w.Code, w.Body)
	}
	if w := send(http.MethodGet, "/api/settings/external-access", "", userHeaders()); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("an unwired dependency must fail closed: %d %s", w.Code, w.Body)
	}
}

func TestAnUnconfiguredRuntimeIsNotServed(t *testing.T) {
	e := newEnv(t)
	e.routed()
	Reset()
	if w := send(http.MethodGet, "/api/settings/time-zone", "", userHeaders()); w.Code != http.StatusBadGateway || len(e.up.Seen()) != 1 {
		t.Fatalf("= %d %s unhandled %v", w.Code, w.Body, e.up.Seen())
	}
}
