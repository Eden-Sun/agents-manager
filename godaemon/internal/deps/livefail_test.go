package deps

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLiveFailAndNotWiredAnswerRustShapesOnlyInLive(t *testing.T) {
	t.Cleanup(Reset)
	var forwarded int
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		forwarded++
		w.WriteHeader(http.StatusTeapot)
	})
	call := func(f func(http.ResponseWriter, *http.Request)) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		f(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil))
		return rec
	}
	fail := func(w http.ResponseWriter, r *http.Request) { Fail(w, r, errors.New("disk <full>")) }

	Configure(Deps{Upstream: up})
	if call(fail).Code != http.StatusTeapot || call(NotWired).Code != http.StatusTeapot || forwarded != 2 {
		t.Fatalf("outside live both must keep forwarding, forwarded=%d", forwarded)
	}

	Configure(Deps{Upstream: up, Standalone: true, Live: true})
	if rec := call(fail); rec.Code != http.StatusBadGateway || rec.Body.String() != `{"error":"upstream","message":"disk <full>"}` || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("live Fail: %d %q", rec.Code, rec.Body.String())
	}
	if rec := call(NotWired); rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` {
		t.Fatalf("live NotWired: %d %q", rec.Code, rec.Body.String())
	}
	if rec := call(NotReady); rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"error":"not_ready"}` || rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("live NotReady: %d %q retry=%q", rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"))
	}
	if forwarded != 2 {
		t.Fatalf("live forwarded %d", forwarded)
	}
}
