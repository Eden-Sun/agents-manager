package server

import (
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

const apiNotFoundBody = `{"error":"not_found","what":"route"}`

const distMissing = "web/dist 尚未建置：先 bun run build，再把 web/dist 複製到 godaemon/internal/webui/dist"

func standaloneRig(web fstest.MapFS, hits *int) http.Handler {
	fallback := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		*hits++
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("fallback"))
	})
	return Standalone(web, fallback, always)
}

func TestStandaloneSpaRoutesAnswerTheShellWithoutUpstream(t *testing.T) {
	for _, p := range []string{"/settings", "/bots/abc", "/bots/abc/x", "/assets/%E4%B8%8D%E5%AD%98%E5%9C%A8.js", "/apis", "/wsx"} {
		for _, m := range []string{http.MethodGet, http.MethodHead} {
			var hits int
			rec := send(standaloneRig(builtWeb(), &hits), m, p, nil)
			if rec.Code != http.StatusOK || hits != 0 {
				t.Fatalf("%s %s = %d with %d fallback hits, want the shell and no fallback", m, p, rec.Code, hits)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
				t.Fatalf("%s %s Cache-Control = %q", m, p, got)
			}
			if m == http.MethodGet && rec.Body.String() != builtIndex {
				t.Fatalf("GET %s body = %q", p, rec.Body.String())
			}
			if m == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s carried %d body bytes", p, rec.Body.Len())
			}
		}
	}
}

func TestStandaloneAPIAndWSPathsAreNotFoundLikeRust(t *testing.T) {
	for _, p := range []string{"/api", "/api/zzz", "/ws", "/ws/x"} {
		var hits int
		rec := send(standaloneRig(builtWeb(), &hits), http.MethodGet, p, nil)
		if rec.Code != http.StatusNotFound || rec.Body.String() != apiNotFoundBody || rec.Header().Get("Content-Type") != "application/json" || hits != 0 {
			t.Fatalf("GET %s = %d %q (%s) with %d fallback hits", p, rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"), hits)
		}
	}
}

func TestStandaloneBridgePathsNeverGetTheShell(t *testing.T) {
	for _, p := range []string{"/hook/x", "/relay/x", "/build-slots/x"} {
		var hits int
		rec := send(standaloneRig(builtWeb(), &hits), http.MethodGet, p, nil)
		if rec.Code != http.StatusTeapot || rec.Body.String() != "fallback" || hits != 1 {
			t.Fatalf("GET %s = %d %q with %d fallback hits, want the fallback once", p, rec.Code, rec.Body.String(), hits)
		}
	}
}

func TestStandaloneInternalPathsStayRefusedByGo(t *testing.T) {
	var hits int
	rec := send(standaloneRig(builtWeb(), &hits), http.MethodGet, "/internal/x", nil)
	if rec.Code != http.StatusNotFound || hits != 0 {
		t.Fatalf("GET /internal/x = %d with %d fallback hits", rec.Code, hits)
	}
}

func TestStandaloneWritesNeverGetTheShell(t *testing.T) {
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		var hits int
		rec := send(standaloneRig(builtWeb(), &hits), m, "/settings", nil)
		if strings.Contains(rec.Body.String(), builtIndex) || hits != 1 {
			t.Fatalf("%s /settings = %d %q with %d fallback hits, want the fallback once", m, rec.Code, rec.Body.String(), hits)
		}
	}
}

func TestStandaloneWithoutDistSaysSoOnEveryShellRoute(t *testing.T) {
	for _, p := range []string{"/", "/settings", "/bots/abc", "/bots/abc/x", "/assets/missing.js"} {
		var hits int
		rec := send(standaloneRig(fstest.MapFS{".gitkeep": {}}, &hits), http.MethodGet, p, nil)
		if rec.Code != http.StatusServiceUnavailable || strings.TrimSuffix(rec.Body.String(), "\n") != distMissing || hits != 0 {
			t.Fatalf("GET %s = %d %q with %d fallback hits", p, rec.Code, rec.Body.String(), hits)
		}
	}
}

func TestUpstreamModeForwardsEveryNoUpstreamPathExactlyOnce(t *testing.T) {
	type call struct{ method, path string }
	calls := []call{
		{http.MethodGet, "/settings"}, {http.MethodHead, "/settings"}, {http.MethodGet, "/bots/abc"},
		{http.MethodGet, "/bots/abc/x"}, {http.MethodGet, "/assets/missing.js"}, {http.MethodGet, "/api"},
		{http.MethodGet, "/api/zzz"}, {http.MethodPost, "/api/zzz"}, {http.MethodGet, "/ws"}, {http.MethodGet, "/ws/x"},
		{http.MethodGet, "/hook/x"}, {http.MethodGet, "/internal/x"}, {http.MethodGet, "/relay/x"},
		{http.MethodGet, "/build-slots/x"}, {http.MethodPost, "/settings"}, {http.MethodPut, "/settings"},
		{http.MethodDelete, "/settings"}, {http.MethodGet, "/apis"}, {http.MethodGet, "/wsx"},
	}
	for _, c := range calls {
		var hits int
		h := New(builtWeb(), countingUpstream(&hits), always)
		rec := send(h, c.method, c.path, nil)
		if c.path == "/internal/x" {
			if rec.Code != http.StatusNotFound || hits != 0 {
				t.Fatalf("%s %s = %d with %d upstream hits, want Go's own 404", c.method, c.path, rec.Code, hits)
			}
			continue
		}
		if rec.Code != http.StatusTeapot || rec.Body.String() != "rust" || hits != 1 {
			t.Fatalf("%s %s = %d %q with %d upstream hits, want upstream once", c.method, c.path, rec.Code, rec.Body.String(), hits)
		}
	}
}

func TestIsolatedAnswersTheShellWithoutAnUpstream(t *testing.T) {
	var hits int
	reject := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ })
	h := Isolated(builtWeb(), reject)
	rec := send(h, http.MethodGet, "/settings", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != builtIndex || hits != 0 {
		t.Fatalf("isolated /settings = %d %q with %d reject hits", rec.Code, rec.Body.String(), hits)
	}
	if rec := send(h, http.MethodGet, "/api/zzz", nil); rec.Code != http.StatusNotFound || hits != 0 {
		t.Fatalf("isolated /api/zzz = %d", rec.Code)
	}
}

func TestStandaloneDirectoriesNeverGetTheShell(t *testing.T) {
	for _, p := range []string{"/assets", "/assets/"} {
		var hits int
		rec := send(standaloneRig(builtWeb(), &hits), http.MethodGet, p, nil)
		if rec.Body.String() == builtIndex || rec.Code != http.StatusTeapot || hits != 1 {
			t.Fatalf("GET %s = %d %q with %d fallback hits, want the fallback once", p, rec.Code, rec.Body.String(), hits)
		}
	}
}
