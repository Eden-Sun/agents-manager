package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func TestStateHTTPTracksIndependentConnectionTransitions(t *testing.T) {
	t.Setenv(deps.ReadRoutesEnv, "/api/state")
	e := bp1Core(t)
	e.runtime(nil)
	ctx := context.Background()
	check := func(step string, main, def bool) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		r.Header.Set("X-AM-Token", bp1UIToken)
		w := httptest.NewRecorder()
		e.handler.ServeHTTP(w, r)
		v := w7JSON(t, w, http.StatusOK)
		if v["connected"] != main || v["default_connected"] != def {
			t.Fatalf("%s: connected=%v default_connected=%v, want %v %v", step, v["connected"], v["default_connected"], main, def)
		}
		if len(e.upstream) != 0 {
			t.Fatalf("%s: state was forwarded: %v", step, e.upstream)
		}
	}
	in := e.c.events.in
	in.MainConnected(ctx, true)
	in.DefaultConnected(ctx, true)
	check("both connected", true, true)
	in.MainConnected(ctx, false)
	check("main disconnected", false, true)
	in.MainConnected(ctx, true)
	check("main reconnected", true, true)
	in.DefaultConnected(ctx, false)
	check("default disconnected", true, false)
	in.DefaultConnected(ctx, true)
	check("default reconnected", true, true)
}
