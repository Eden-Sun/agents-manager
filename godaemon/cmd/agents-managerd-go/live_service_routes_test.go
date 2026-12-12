package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

func seedMaintenanceServices(t *testing.T, dir string) {
	t.Helper()
	for _, id := range serviceTokenIDs {
		path := filepath.Join(dir, auth.ServiceTokenPath(id))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("test-"+id), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLiveMaintenanceServiceRoutes(t *testing.T) {
	const swap, upgrade = "daemon-swap", "herdr-upgrade"
	opts := liveFixture(t)
	seedMaintenanceServices(t, opts.dataDir)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	c.state.Startup.SetReady(true)
	h := c.liveHandler(fstest.MapFS{})
	for _, tc := range []struct {
		method, path, body string
		swap, upgrade      int
	}{
		{"GET", "/api/supervisor", "", 200, 403},
		{"GET", "/api/supervisor/health", "", 200, 200},
		{"GET", "/api/supervisor/state", "", 200, 200},
		{"GET", "/api/supervisor/leases", "", 200, 403},
		{"GET", "/api/supervisor/maintenance/safety", "", 200, 403},
		{"GET", "/api/capabilities", "", 403, 200},
		{"GET", "/api/panes", "", 403, 200},
		{"POST", "/api/services/daemon-swap/restart-window", `{"owner":"","commit":""}`, 400, 403},
		{"POST", "/api/supervisor/leases/restart/renew", `{"owner":"fixture","fence":1}`, 409, 403},
		{"POST", "/api/supervisor/leases/restart/release", `{"owner":"fixture","fence":1}`, 404, 403},
		{"POST", "/api/services/daemon-swap/probe/missing", "", 404, 403},
		{"POST", "/api/services/herdr-upgrade/notify", `{"text":""}`, 403, 400},
		{"POST", "/api/services/herdr-upgrade/resume/missing", "", 403, 404},
		{"GET", "/api/state", "", 403, 403},
		{"POST", "/api/supervisor/leases/restart/acquire", "{}", 403, 403},
		{"POST", "/api/supervisor/leases/other/renew", "{}", 403, 403},
		{"POST", "/api/services/daemon-swap/probe/bad.id", "", 403, 403},
		{"POST", "/api/services/herdr-upgrade/resume/bad.id", "", 403, 403},
	} {
		for id, want := range map[string]int{swap: tc.swap, upgrade: tc.upgrade} {
			t.Run(id+"/"+tc.method+tc.path, func(t *testing.T) {
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.Host = "127.0.0.1:45678"
				req.RemoteAddr = "127.0.0.1:43210"
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-AM-Service-Id", id)
				req.Header.Set("X-AM-Service-Token", "test-"+id)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != want || want == 403 && !strings.Contains(rec.Body.String(), "service scope denied") {
					t.Fatalf("want %d, got %d: %.160s", want, rec.Code, rec.Body.String())
				}
			})
		}
	}
}

func TestShadowMaintenanceServiceRoutes(t *testing.T) {
	c, h, _ := shadowAPI(t)
	seedMaintenanceServices(t, c.shadowRoot)
	for _, tc := range []struct {
		id, path string
		want     int
	}{
		{"daemon-swap", "/api/supervisor/leases", 503},
		{"herdr-upgrade", "/api/capabilities", 403},
		{"herdr-upgrade", "/api/panes", 403},
	} {
		headers := map[string]string{"X-AM-Service-Id": tc.id, "X-AM-Service-Token": "test-" + tc.id}
		if code, _ := daemonCall(t, h, "GET", tc.path, headers, nil); code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.path, code, tc.want)
		}
	}
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("shadow outbound calls: %d", n)
	}
}
