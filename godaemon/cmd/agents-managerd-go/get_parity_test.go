package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	apibuildslots "github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildslots"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func liveGet(t *testing.T, fx liveAuthzFixture, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+target, nil)
	req.Header.Set("X-AM-Token", fx.ids.UIToken)
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec, req)
	return rec
}

func TestLiveGetBadInputAnswersLikeRust(t *testing.T) {
	fx := newLiveAuthzFixture(t)
	cases := []struct {
		target string
		body   string
	}{
		{"/api/judge/shadow?limit=b1", `{"error":"bad_request","message":"Failed to deserialize query string: limit: invalid digit found in string"}`},
		{"/api/models?b1", `{"error":"bad_request","message":"Failed to deserialize query string: missing field ` + "`kind`" + `"}`},
		{"/api/projects/pa/issues/b1b1", `{"error":"bad_request","message":"Invalid URL: Cannot parse value at index 1 with value ` + "`b1b1`" + ` to a ` + "`u64`" + `"}`},
	}
	for _, c := range cases {
		rec := liveGet(t, fx, c.target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400 (body %q)", c.target, rec.Code, rec.Body.String())
		}
		if got := rec.Body.String(); got != c.body {
			t.Fatalf("%s: body\n got %s\nwant %s", c.target, got, c.body)
		}
	}
}

func TestLiveBuildSlotsIsServedFromTheLiveStore(t *testing.T) {
	fx := newLiveAuthzFixture(t)
	apibuildslots.SetLiveStore(nil)
	t.Cleanup(func() { apibuildslots.SetLiveStore(nil) })
	dir := t.TempDir()
	conn, store, release, err := db.OpenLiveCore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	c := &core{store: store, rt: ports.RuntimeSet{Mode: ports.ModeLive}}
	c.serveBuildSlots()
	deps.Configure(deps.Deps{
		DB: conn, DataDir: dir, UIToken: auth.Fixed(fx.ids.UIToken),
		Standalone: true, Live: true, Upstream: http.NotFoundHandler(),
	})
	t.Cleanup(deps.Reset)
	rec := liveGet(t, fx, "/api/build-slots")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
}
