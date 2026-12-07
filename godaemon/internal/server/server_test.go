package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

var upstream = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusTeapot)
	_, _ = w.Write([]byte("rust"))
})

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHealthz(t *testing.T) {
	rec := get(t, New(fstest.MapFS{}, upstream), "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got, want := rec.Body.String(), `{"ok":true,"impl":"go"}`; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestRootServesIndexWhenBuilt(t *testing.T) {
	web := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>agm")}}
	rec := get(t, New(web, upstream), "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	if string(body) != "<!doctype html>agm" {
		t.Fatalf("body = %q", body)
	}
}

func TestRootIs503WithoutDist(t *testing.T) {
	rec := get(t, New(fstest.MapFS{".gitkeep": {}}, upstream), "/")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestUnregisteredRoutesGoUpstream(t *testing.T) {
	web := fstest.MapFS{"index.html": {Data: []byte("agm")}, "assets/app.js": {Data: []byte("js")}}
	h := New(web, upstream)
	if rec := get(t, h, "/api/state"); rec.Code != http.StatusTeapot || rec.Body.String() != "rust" {
		t.Fatalf("/api/state = %d %q, want upstream", rec.Code, rec.Body.String())
	}
	if rec := get(t, h, "/assets/app.js"); rec.Body.String() != "js" {
		t.Fatalf("embedded asset = %q, want js", rec.Body.String())
	}
	if rec := get(t, h, "/assets/missing.js"); rec.Code != http.StatusTeapot {
		t.Fatalf("missing asset = %d, want upstream", rec.Code)
	}
}
