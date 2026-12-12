package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func x13Front(t *testing.T, c *core, rust http.Handler) http.Handler {
	t.Helper()
	t.Setenv(deps.P2GroupsEnv, strings.Join(deps.RegisteredGroups(), ","))
	t.Setenv(deps.ReadRoutesEnv, "")
	if err := os.Unsetenv(deps.ReadRoutesEnv); err != nil {
		t.Fatal(err)
	}
	if rust == nil {
		rust = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected upstream request %s %s", r.Method, r.RequestURI)
			w.WriteHeader(http.StatusBadGateway)
		})
	}
	up := deps.Forwarded(rust)
	deps.Configure(deps.Deps{DB: c.conn, UIToken: auth.Fixed(supUIToken), Upstream: up})
	t.Cleanup(deps.Reset)
	return buildHandler(fstest.MapFS{}, up, func(*http.Request) bool { return false }, func() access.State { return access.Disabled })
}

func x13Request(method, uri, body string, headers http.Header) *http.Request {
	r := httptest.NewRequest(method, uri, strings.NewReader(body))
	r.Host, r.RemoteAddr = "localhost:7791", "127.0.0.1:5555"
	r.Header = headers.Clone()
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

func x13Serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func x13Response(t *testing.T, w *httptest.ResponseRecorder, status int, allow, body string) {
	t.Helper()
	var allows []string
	if allow != "" {
		allows = []string{allow}
	}
	if w.Code != status || !reflect.DeepEqual(w.Header().Values("Allow"), allows) || w.Body.String() != body ||
		w.Header().Get(deps.ServedByHeader) != "go" {
		t.Errorf("status=%d Allow=%q body=%q served-by=%q, want %d %q %q go",
			w.Code, w.Header().Values("Allow"), w.Body.String(), w.Header().Get(deps.ServedByHeader), status, allows, body)
	}
}

func x13Exec(t *testing.T, c *core, query string, args ...any) {
	t.Helper()
	if _, err := c.conn.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func x13Project(t *testing.T, c *core, id string) {
	t.Helper()
	x13Exec(t, c, "INSERT INTO projects(id,path,label,created_at) VALUES(?,?,?,'2026-01-01T00:00:00Z')", id, t.TempDir(), id)
}

func x13Bot(t *testing.T, c *core, project, id string) http.Header {
	t.Helper()
	token := "fixture-" + id
	x13Exec(t, c, `INSERT INTO bots(id,project_id,name,kind,hook_token,created_at)
		VALUES(?,?,?,'claude',?,'2026-01-01T00:00:00Z')`, id, project, id, token)
	return http.Header{"X-Am-Bot-Id": {id}, "X-Am-Bot-Token": {token}}
}

func TestX13AgmMethodGate(t *testing.T) {
	c := shadowCore(t, nil)
	x13Project(t, c, "roles")
	plain := x13Bot(t, c, "roles", "plain")
	patrol := x13Bot(t, c, "roles", "patrol")
	responder := x13Bot(t, c, "roles", "responder")
	x13Exec(t, c, `INSERT INTO supervisors(id,bot_id,project_id,created_at,updated_at)
		VALUES('AGM','patrol','roles','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	x13Exec(t, c, `INSERT INTO supervisor_roles(role,bot_id,project_id,cwd,created_at,updated_at)
		VALUES('responder','responder','roles',?,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, t.TempDir())
	h := x13Front(t, c, nil)

	for _, route := range []struct{ uri, allow string }{
		{"/api/search/messages", "GET,HEAD"},
		{"/api/supervisor", "GET,HEAD"},
		{"/api/supervisor/approvals", "GET,HEAD,POST"},
		{"/api/supervisor/approvals/item/decide", "POST"},
		{"/api/supervisor/assignments", "GET,HEAD,POST"},
		{"/api/supervisor/assignments/item", "GET,HEAD"},
		{"/api/supervisor/assignments/item/review", "POST"},
		{"/api/supervisor/build-inputs", "GET,HEAD"},
		{"/api/supervisor/cli", "GET,HEAD,POST"},
		{"/api/supervisor/evidence", "GET,HEAD"},
		{"/api/supervisor/fallback", "POST"},
		{"/api/supervisor/handoff", "GET,HEAD,PUT"},
		{"/api/supervisor/health", "GET,HEAD"},
		{"/api/supervisor/herdr-maintenance", "GET,HEAD"},
		{"/api/supervisor/inbox", "GET,HEAD"},
		{"/api/supervisor/incidents", "GET,HEAD"},
		{"/api/supervisor/leases", "GET,HEAD"},
		{"/api/supervisor/maintenance/safety", "GET,HEAD"},
		{"/api/supervisor/ops-alerts", "POST"},
		{"/api/supervisor/persona", "GET,HEAD,PUT"},
		{"/api/supervisor/responder", "GET,HEAD"},
		{"/api/supervisor/responder/persona", "GET,HEAD,PUT"},
		{"/api/supervisor/responder/setup", "POST"},
		{"/api/supervisor/responder/start", "POST"},
		{"/api/supervisor/responder/stop", "POST"},
		{"/api/supervisor/setup", "POST"},
		{"/api/supervisor/start", "POST"},
		{"/api/supervisor/state", "GET,HEAD"},
		{"/api/supervisor/stop", "POST"},
	} {
		t.Run(strings.TrimPrefix(route.uri, "/api/"), func(t *testing.T) {
			t.Run("user", func(t *testing.T) {
				w := x13Serve(h, x13Request(http.MethodOptions, route.uri, "", userHeader()))
				x13Response(t, w, http.StatusMethodNotAllowed, route.allow, "")
			})
			switch route.uri {
			case "/api/supervisor/approvals", "/api/supervisor/assignments", "/api/supervisor/assignments/item",
				"/api/supervisor/evidence", "/api/supervisor/incidents", "/api/supervisor/leases":
				return
			}
			t.Run("anonymous", func(t *testing.T) {
				w := x13Serve(h, x13Request(http.MethodOptions, route.uri, "", nil))
				x13Response(t, w, http.StatusUnauthorized, "", `{"error":"missing or bad API credential"}`)
			})
			t.Run("plain", func(t *testing.T) {
				w := x13Serve(h, x13Request(http.MethodOptions, route.uri, "", plain))
				var got map[string]string
				want := map[string]string{
					"error": "forbidden", "reason": "role_required", "bot_id": "plain",
					"message": "這支只給 AGM 角色（巡檢／協調者）或沒有 bot 身份的使用者：這顆 bot 證明得了自己，但它不是巡檢也不是協調者",
				}
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(got, want) ||
					w.Code != http.StatusForbidden || len(w.Header().Values("Allow")) != 0 || w.Header().Get(deps.ServedByHeader) != "go" {
					t.Errorf("status=%d headers=%v body=%s, want 403 and %v", w.Code, w.Header(), w.Body, want)
				}
			})
			for _, caller := range []struct {
				name    string
				headers http.Header
			}{{"patrol", patrol}, {"responder", responder}} {
				t.Run(caller.name, func(t *testing.T) {
					w := x13Serve(h, x13Request(http.MethodOptions, route.uri, "", caller.headers))
					x13Response(t, w, http.StatusMethodNotAllowed, route.allow, "")
				})
			}
		})
	}
}

func TestX13PublicMethodMismatch(t *testing.T) {
	h := x13Front(t, shadowCore(t, nil), nil)
	for _, route := range []struct{ uri, allow string }{
		{"/api/session", "GET,HEAD"},
		{"/api/healthz", "GET,HEAD"},
		{"/relay/kids", "POST"},
		{"/hook/claude", "POST"},
		{"/build-slots/acquire", "POST"},
		{"/ws", "GET,HEAD"},
	} {
		t.Run(strings.TrimPrefix(route.uri, "/"), func(t *testing.T) {
			w := x13Serve(h, x13Request(http.MethodOptions, route.uri, "", nil))
			x13Response(t, w, http.StatusMethodNotAllowed, route.allow, "")
		})
	}
}

func TestX13AllowIncludesOrderedWriteMethods(t *testing.T) {
	h := x13Front(t, shadowCore(t, nil), nil)
	for _, route := range []struct{ uri, allow string }{
		{"/api/schedules/item", "GET,HEAD,PATCH,DELETE"},
		{"/api/bots/item/base-snapshot", "GET,HEAD,PUT,DELETE"},
	} {
		t.Run(strings.TrimPrefix(route.uri, "/"), func(t *testing.T) {
			w := x13Serve(h, x13Request(http.MethodOptions, route.uri, "", userHeader()))
			x13Response(t, w, http.StatusMethodNotAllowed, route.allow, "")
		})
	}
}

func TestX13MethodMismatchForwardsWithPartialOwnership(t *testing.T) {
	const route = "/api/projects/{id}/schedules"
	const uri = "/api/projects/one%2ftwo/schedules?probe=%2F"
	const body = `{"probe":"body"}`
	for _, tc := range []struct {
		name, groups, reads string
	}{
		{"write-group-off", "", route},
		{"read-unlisted", "schedules", "/api/session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := x13Front(t, shadowCore(t, nil), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				data, err := io.ReadAll(r.Body)
				if err != nil || string(data) != body || r.Method != http.MethodPut || r.RequestURI != uri ||
					r.URL.Path != "/api/projects/one/two/schedules" || r.URL.RawPath != "/api/projects/one%2ftwo/schedules" ||
					r.URL.RawQuery != "probe=%2F" || r.Header.Get("X-Method-Probe") != "keep" ||
					r.Header.Get("X-AM-Token") != supUIToken || r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("forwarded %s %s URL=%#v headers=%v body=%q read error=%v", r.Method, r.RequestURI, r.URL, r.Header, data, err)
				}
				w.Header().Set("X-Rust-Fixture", "yes")
				w.WriteHeader(http.StatusTeapot)
				_, _ = io.WriteString(w, "upstream fixture")
			}))
			t.Setenv(deps.P2GroupsEnv, tc.groups)
			t.Setenv(deps.ReadRoutesEnv, tc.reads)
			r := x13Request(http.MethodPut, uri, body, userHeader())
			r.Header.Set("X-Method-Probe", "keep")
			w := x13Serve(h, r)
			if calls != 1 || w.Code != http.StatusTeapot || w.Body.String() != "upstream fixture" ||
				w.Header().Get("X-Rust-Fixture") != "yes" || len(w.Header().Values("Allow")) != 0 ||
				w.Header().Get(deps.ServedByHeader) != "" {
				t.Errorf("upstream calls=%d status=%d headers=%v body=%q", calls, w.Code, w.Header(), w.Body.String())
			}
		})
	}
}

func TestX13StaticUpdateRestartRejectsPatchWithoutWritingBot(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.serveAPI = true })
	t.Cleanup(func() { c.shutdown(nil) })
	probes := 0
	h := x13Front(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/healthz" || r.RequestURI != "" {
			t.Errorf("unexpected upstream request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		probes++
		w.WriteHeader(http.StatusOK)
	}))
	x13Project(t, c, "pin-project")
	x13Bot(t, c, "pin-project", "update-restart")
	x13Bot(t, c, "pin-project", "patch-control")
	primary := func(id string) [2]int {
		t.Helper()
		var result [2]int
		if err := c.conn.QueryRow("SELECT is_primary,primary_position FROM bots WHERE id=?", id).Scan(&result[0], &result[1]); err != nil {
			t.Fatal(err)
		}
		return result
	}
	const body = `{"primary":true}`
	before := primary("update-restart")
	control := x13Serve(h, x13Request(http.MethodPatch, "/api/bots/patch-control", body, userHeader()))
	if control.Code != http.StatusOK || primary("patch-control")[0] != 1 || probes != 1 {
		t.Fatalf("registered PATCH control did not pin the bot with one readiness probe: status=%d body=%s probes=%d", control.Code, control.Body, probes)
	}
	beforeSeq := c.bus.CurrentSeq()
	w := x13Serve(h, x13Request(http.MethodPatch, "/api/bots/update-restart", body, userHeader()))
	x13Response(t, w, http.StatusMethodNotAllowed, "GET,HEAD,POST,DELETE", "")
	if got := primary("update-restart"); got != before || probes != 1 {
		t.Errorf("blocked PATCH changed primary fields or probed upstream: fields=%v (before=%v), probes=%d (want 1)", got, before, probes)
	}
	if got := c.bus.CurrentSeq(); got != beforeSeq {
		t.Errorf("blocked PATCH emitted events: before=%d after=%d", beforeSeq, got)
	}
}

func TestX13RegisteredPathValueDecodesExactlyOnce(t *testing.T) {
	c := shadowCore(t, nil)
	h := x13Front(t, c, nil)
	for _, fixture := range []struct{ project, bot, schedule string }{
		{"one/two", "slash-bot", "slash-schedule"},
		{"one%2Ftwo", "percent-bot", "percent-schedule"},
	} {
		x13Project(t, c, fixture.project)
		x13Bot(t, c, fixture.project, fixture.bot)
		x13Exec(t, c, `INSERT INTO schedules(id,project_id,bot_id,name,prompt,mode,tz,spec_json,created_at,updated_at)
			VALUES(?,?,?,'fixture','prompt','daily','UTC','{}','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
			fixture.schedule, fixture.project, fixture.bot)
	}
	for _, tc := range []struct{ segment, schedule string }{
		{"one%2Ftwo", "slash-schedule"},
		{"one%252Ftwo", "percent-schedule"},
	} {
		t.Run(tc.segment, func(t *testing.T) {
			w := x13Serve(h, x13Request(http.MethodGet, "/api/projects/"+tc.segment+"/schedules", "", userHeader()))
			var got struct{ Schedules []struct{ ID string } }
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK ||
				w.Header().Get(deps.ServedByHeader) != "go" || len(got.Schedules) != 1 || got.Schedules[0].ID != tc.schedule {
				t.Errorf("status=%d headers=%v body=%s, want schedule %s", w.Code, w.Header(), w.Body, tc.schedule)
			}
		})
	}
	t.Run("invalid-utf8", func(t *testing.T) {
		w := x13Serve(h, x13Request(http.MethodGet, "/api/projects/%FF/schedules", "", userHeader()))
		x13Response(t, w, http.StatusBadRequest, "", "{\"error\":\"bad_request\",\"message\":\"Invalid URL: Invalid UTF-8 in `id`\"}")
	})
}

func TestX13UnknownShadowAPIWriteIsNotFoundWithoutAuth(t *testing.T) {
	_, h, _ := shadowAPI(t)
	w := x13Serve(h, x13Request(http.MethodDelete, "/api/x13-unregistered", "", nil))
	x13Response(t, w, http.StatusNotFound, "", `{"error":"not_found","what":"route"}`)
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("content type=%q, want application/json", got)
	}
}
