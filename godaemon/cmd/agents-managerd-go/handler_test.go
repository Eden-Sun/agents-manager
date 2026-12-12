package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/proxy"
)

const tailnetPeer = "100.80.47.75:40000"

func TestRustStartingSendsEveryExternalRouteToRustAndRunsNoGoHandler(t *testing.T) {
	var hits []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":"starting"}`)
	}))
	defer up.Close()
	p, err := proxy.New(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	web := fstest.MapFS{"index.html": {Data: []byte("<html>web</html>")}, "app.js": {Data: []byte("x")}}
	paths := []string{"/healthz", "/", "/index.html", "/app.js", "/api/settings/time-zone"}

	h := buildHandler(web, p, ownWeb(webEmbedded), func() access.State { return access.Deferred })
	for _, path := range paths {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host, r.RemoteAddr = "device.tail123.ts.net", tailnetPeer
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), `"impl"`) || strings.Contains(rec.Body.String(), "<html>") {
			t.Fatalf("%s answered by Go: %d %q", path, rec.Code, rec.Body.String())
		}
	}
	if strings.Join(hits, " ") != strings.Join(paths, " ") {
		t.Fatalf("upstream saw %v, want %v", hits, paths)
	}
}

func TestEnabledExternalRoutesStillAnswerInGo(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("enabled request reached upstream: %s", r.URL.Path)
	}))
	defer up.Close()
	p, err := proxy.New(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := buildHandler(fstest.MapFS{"index.html": {Data: []byte("<html>web</html>")}}, p, ownWeb(webEmbedded), func() access.State { return access.Enabled })
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r.Host, r.RemoteAddr = "device.tail123.ts.net", tailnetPeer
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"impl":"go"`) {
		t.Fatalf("enabled healthz = %d %q", rec.Code, rec.Body.String())
	}
}
