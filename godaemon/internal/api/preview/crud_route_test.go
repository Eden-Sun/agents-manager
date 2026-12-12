package preview

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func call(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Host = "127.0.0.1:7788"
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func asUser() []string { return []string{"X-AM-Token", uiToken} }
func asBot() []string  { return []string{"X-AM-Bot-Id", "b1", "X-AM-Bot-Token", botToken} }

func jsonBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("not JSON: %d %q", w.Code, w.Body)
	}
	return v
}

func TestPreviewStartAndStopAreUserOrAgmAndABotNeverReachesTheServiceOrRust(t *testing.T) {
	up := setup(t, true, true)
	for _, m := range []string{http.MethodPost, http.MethodDelete} {
		w := call(m, "/api/bots/b1/preview", "", asBot()...)
		if w.Code != http.StatusForbidden || w.Body.String() != `{"error":"forbidden","reason":"user_only"}` {
			t.Fatalf("bot %s = %d %s", m, w.Code, w.Body)
		}
		if w := call(m, "/api/bots/b1/preview", ""); w.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s = %d", m, w.Code)
		}
	}
	if up.hits != 0 {
		t.Fatalf("refused requests reached Rust %d times", up.hits)
	}
}

func TestABotCannotReadAnotherBotsPreview(t *testing.T) {
	up := setup(t, true, true)
	if w := call(http.MethodGet, "/api/bots/b2/preview", "", asBot()...); w.Code != http.StatusForbidden {
		t.Fatalf("bot reading b2 = %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodGet, "/api/bots/b1/preview", "", asBot()...); w.Code != http.StatusOK {
		t.Fatalf("bot reading itself = %d %s", w.Code, w.Body)
	}
	if up.hits != 0 {
		t.Fatalf("reached Rust %d times", up.hits)
	}
}

func TestPreviewRoutesGoToRustUntilTheGroupIsOpenAndTheServiceInstalled(t *testing.T) {
	for _, c := range []struct {
		name                   string
		groupOn, installed     bool
		wantRust, wantNotWired bool
	}{
		{"group off", false, true, true, false},
		{"group on, not installed", true, false, false, true},
		{"group on, installed", true, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
				up := setup(t, c.groupOn, c.installed)
				w := call(m, "/api/bots/b1/preview", "", asUser()...)
				if c.wantNotWired {
					const body = `{"error":"unavailable","reason":"not_wired","what":"preview service"}`
					if w.Code != http.StatusServiceUnavailable || w.Body.String() != body || up.hits != 0 {
						t.Fatalf("%s: must be answered 503 not_wired by Go, not forwarded: %d %s (hits %d)", m, w.Code, w.Body, up.hits)
					}
					continue
				}
				if c.wantRust != (w.Code == http.StatusTeapot && up.hits == 1) {
					t.Fatalf("%s: %d %s (hits %d)", m, w.Code, w.Body, up.hits)
				}
				if !c.wantRust && w.Header().Get("Content-Type") != "application/json" {
					t.Fatalf("%s: not answered as JSON by Go: %q", m, w.Header())
				}
			}
		})
	}
}

func TestTheUserGetsThePreviewStateFromTheService(t *testing.T) {
	setup(t, true, true)
	w := call(http.MethodGet, "/api/bots/b1/preview", "", asUser()...)
	if w.Code != http.StatusOK || jsonBody(t, w)["status"] != "off" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestAnUnknownBotIsTheRustNotFoundShape(t *testing.T) {
	setup(t, true, true)
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		w := call(m, "/api/bots/nobody/preview", "", asUser()...)
		if v := jsonBody(t, w); w.Code != http.StatusNotFound || v["error"] != "not_found" || v["what"] != "bot" {
			t.Fatalf("%s: %d %s", m, w.Code, w.Body)
		}
	}
}

func TestABrokenStartBodyIsTheRustBadRequestShapeAndNeverStarts(t *testing.T) {
	setup(t, true, true)
	w := call(http.MethodPost, "/api/bots/b1/preview", "{", asUser()...)
	v := jsonBody(t, w)
	msg, _ := v["message"].(string)
	if w.Code != http.StatusBadRequest || v["error"] != "bad_request" || !strings.HasPrefix(msg, "preview body: ") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if g := call(http.MethodGet, "/api/bots/b1/preview", "", asUser()...); jsonBody(t, g)["status"] != "off" {
		t.Fatalf("a refused body must not start anything: %s", g.Body)
	}
}

func TestAWhitespaceStartBodyIsTheDefaultRequestNotABadRequest(t *testing.T) {
	setup(t, true, true)
	w := call(http.MethodPost, "/api/bots/b1/preview", " \n\t", asUser()...)
	if v := jsonBody(t, w); w.Code == http.StatusBadRequest && v["error"] == "bad_request" {
		t.Fatalf("whitespace body refused: %s", w.Body)
	}
}
