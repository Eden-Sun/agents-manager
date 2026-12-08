package access

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeferredExternalRequestsGoToUpstreamAndNeverToGoHandlers(t *testing.T) {
	for _, path := range []string{"/healthz", "/", "/index.html", "/api/settings/time-zone"} {
		var goRan, upRan bool
		var upPath string
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { goRan = true; w.WriteHeader(http.StatusOK) })
		up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upRan, upPath = true, r.URL.Path
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		h := Guard(Options{ExternalState: func() State { return Deferred }, Upstream: up})(next)
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host, r.RemoteAddr = "device.tail123.ts.net", tailscale+":40000"
		h.ServeHTTP(httptest.NewRecorder(), r)
		if goRan || !upRan || upPath != path {
			t.Fatalf("%s: goRan=%v upRan=%v upPath=%q", path, goRan, upRan, upPath)
		}
	}
}

func TestDeferredWithoutAnUpstreamFailsClosed(t *testing.T) {
	var goRan bool
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { goRan = true })
	h := Guard(Options{ExternalState: func() State { return Deferred }})(next)
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r.Host, r.RemoteAddr = "device.tail123.ts.net", tailscale+":40000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if goRan || rec.Code != http.StatusForbidden {
		t.Fatalf("goRan=%v code=%d", goRan, rec.Code)
	}
}

func TestDeferredDoesNotChangeLoopbackRequests(t *testing.T) {
	var goRan bool
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { goRan = true; w.WriteHeader(http.StatusOK) })
	h := Guard(Options{ExternalState: func() State { return Deferred }, Upstream: http.NotFoundHandler()})(next)
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r.Host, r.RemoteAddr = "localhost:7791", "127.0.0.1:5555"
	h.ServeHTTP(httptest.NewRecorder(), r)
	if !goRan {
		t.Fatal("a loopback request with a clean Origin must stay on the Go handlers")
	}
}
