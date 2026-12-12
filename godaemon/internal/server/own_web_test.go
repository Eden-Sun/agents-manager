package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func always(*http.Request) bool { return true }

func TestFrontPageAndStaticFilesGoUpstreamWhenGoDoesNotOwnTheWeb(t *testing.T) {
	web := fstest.MapFS{"index.html": {Data: []byte("agm")}, "assets/app.js": {Data: []byte("js")}}
	for _, owned := range []bool{true, false} {
		h := New(web, upstream, func(*http.Request) bool { return owned })
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			for _, p := range []string{"/", "/assets/app.js"} {
				want := http.StatusTeapot
				if owned {
					want = http.StatusOK
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(method, p, nil))
				if rec.Code != want {
					t.Errorf("owned=%v %s %s = %d, want %d", owned, method, p, rec.Code, want)
				}
			}
		}
		if rec := get(t, h, "/healthz"); rec.Code != http.StatusOK || rec.Body.String() != `{"ok":true,"impl":"go"}` {
			t.Errorf("owned=%v /healthz = %d %q", owned, rec.Code, rec.Body)
		}
		if rec := get(t, h, "/internal/emit"); rec.Code != http.StatusNotFound {
			t.Errorf("owned=%v /internal/emit = %d, want 404", owned, rec.Code)
		}
	}
}

func TestOnlyWebRequestsAskWhetherGoOwnsTheWeb(t *testing.T) {
	asked := 0
	h := New(fstest.MapFS{"index.html": {Data: []byte("agm")}}, upstream, func(*http.Request) bool { asked++; return true })
	for _, p := range []string{"/api/state", "/missing.js", "/healthz", "/internal/emit"} {
		get(t, h, p)
	}
	if asked != 0 {
		t.Fatalf("asked %d times for requests that are not web files", asked)
	}
	get(t, h, "/")
	if asked != 1 {
		t.Fatalf("asked %d times, want 1", asked)
	}
}
