package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHealthz(t *testing.T) {
	rec := get(t, New(fstest.MapFS{}), "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got, want := rec.Body.String(), `{"ok":true,"impl":"go"}`; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestRootServesIndexWhenBuilt(t *testing.T) {
	web := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>agm")}}
	rec := get(t, New(web), "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	if string(body) != "<!doctype html>agm" {
		t.Fatalf("body = %q", body)
	}
}

func TestRootIs503WithoutDist(t *testing.T) {
	rec := get(t, New(fstest.MapFS{".gitkeep": {}}), "/")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}
