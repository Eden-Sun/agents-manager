package supapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
)

const routeUIToken = "ui-supapi-token"

type upstreamSpy struct{ hits int }

func (u *upstreamSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/healthz" {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	u.hits++
	w.WriteHeader(http.StatusTeapot)
}

func routedEnv(t *testing.T) (*env, *upstreamSpy) {
	t.Helper()
	e := newEnv(t)
	t.Setenv(deps.P2GroupsEnv, group)
	up := &upstreamSpy{}
	deps.Configure(deps.Deps{DB: e.conn, DataDir: e.live, UIToken: auth.Fixed(routeUIToken), Upstream: up})
	t.Cleanup(deps.Reset)
	Configure(*e.rt)
	t.Cleanup(Reset)
	return e, up
}

func send(method, path, body string, h http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, vs := range h {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

var seg1Routes = []struct {
	method, path, body string
}{
	{http.MethodGet, "/api/supervisor", ""},
	{http.MethodGet, "/api/supervisor/health", ""},
	{http.MethodGet, "/api/supervisor/handoff", ""},
	{http.MethodGet, "/api/supervisor/inbox", ""},
	{http.MethodGet, "/api/supervisor/state", ""},
	{http.MethodGet, "/api/supervisor/persona", ""},
	{http.MethodGet, "/api/supervisor/build-inputs", ""},
	{http.MethodGet, "/api/supervisor/maintenance/safety", ""},
	{http.MethodPut, "/api/supervisor/handoff", `{"summary":"x"}`},
	{http.MethodPost, "/api/supervisor/inbox/e1/ack", ""},
	{http.MethodPost, "/api/supervisor/ops-alerts", `{"source":"s","reason":"r"}`},
	{http.MethodPut, "/api/supervisor/persona", `{"text":"matrix persona","expected_version":0}`},
	{http.MethodPost, "/api/supervisor/persona/adopt-embedded", `{}`},
}

func TestAPlainBotIsRefusedOnEveryRoleOrForbiddenRoute(t *testing.T) {
	e, up := routedEnv(t)
	plain := db.NewULID()
	e.bot(plain, "plain", "plain-tok")
	for _, c := range seg1Routes {
		w := send(c.method, c.path, c.body, botHeaders(plain, "plain-tok"))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s by a plain bot = %d %s, want 403", c.method, c.path, w.Code, w.Body)
		}
	}
	if up.hits != 0 {
		t.Fatalf("plain bot requests reached Rust %d times", up.hits)
	}
}

func TestARequestWithoutIdentityIsRefused(t *testing.T) {
	_, up := routedEnv(t)
	for _, c := range seg1Routes {
		w := send(c.method, c.path, c.body, nil)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without credentials = %d, want 401", c.method, c.path, w.Code)
		}
	}
	if up.hits != 0 {
		t.Fatalf("anonymous requests reached Rust %d times", up.hits)
	}
}

func TestTheUserAndAnAgmRoleReachTheGoHandlers(t *testing.T) {
	e, up := routedEnv(t)
	agm := e.agmRole()
	user := http.Header{}
	user.Set("X-AM-Token", routeUIToken)
	for _, h := range []http.Header{user, agm} {
		w := send(http.MethodGet, "/api/supervisor/build-inputs", "", h)
		if w.Code != http.StatusOK {
			t.Fatalf("build-inputs = %d %s", w.Code, w.Body)
		}
		w = send(http.MethodGet, "/api/supervisor", "", h)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"reason":"not_wired"`) {
			t.Fatalf("an unwired dependency must fail closed: %d %s", w.Code, w.Body)
		}
	}
	w := send(http.MethodPut, "/api/supervisor/handoff", `{"summary":`, user)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"error":"bad_request"`) {
		t.Fatalf("bad JSON = %d %s", w.Code, w.Body)
	}
	w = send(http.MethodPut, "/api/supervisor/handoff", `{}`, user)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing summary = %d %s", w.Code, w.Body)
	}
	if up.hits != 0 {
		t.Fatalf("Go-owned requests reached Rust %d times", up.hits)
	}
}

func TestAnUnconfiguredRuntimeHandsTheRequestToRust(t *testing.T) {
	_, up := routedEnv(t)
	Reset()
	user := http.Header{}
	user.Set("X-AM-Token", routeUIToken)
	w := send(http.MethodGet, "/api/supervisor/build-inputs", "", user)
	if w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatalf("= %d hits=%d", w.Code, up.hits)
	}
}

type refusedMaintenance struct {
	fakeMaint
	err error
}

func (m refusedMaintenance) AcquireWithRequest(context.Context, AcquireRequest) (map[string]any, error) {
	return nil, m.err
}

func TestLeaseAcquireMaintenanceErrors(t *testing.T) {
	e, _ := routedEnv(t)
	headers := http.Header{}
	headers.Set("X-AM-Token", routeUIToken)
	for _, tc := range []struct {
		err    *maint.Error
		status int
		body   string
	}{
		{
			err:    &maint.Error{Kind: "bad", Msg: "commit must be 7-64 hex characters (a git sha)"},
			status: http.StatusBadRequest,
			body:   `{"error":"bad_request","message":"commit must be 7-64 hex characters (a git sha)"}`,
		},
		{
			err:    &maint.Error{Kind: "not_found", Msg: "approval not found"},
			status: http.StatusNotFound,
			body:   `{"error":"not_found","what":"approval"}`,
		},
		{
			err: &maint.Error{Kind: "conflict", Msg: "the approval was granted to someone else", Detail: map[string]any{
				"reason": "approval_owner_mismatch", "approval_id": "approval-1", "requester": "other", "owner": "ops",
				"hint": "acquire 的 --owner 要跟申請時的 --requester 一樣；要自己開窗口就自己申請一筆",
			}},
			status: http.StatusConflict,
			body:   `{"error":"conflict","reason":"approval_owner_mismatch","approval_id":"approval-1","requester":"other","owner":"ops","hint":"acquire 的 --owner 要跟申請時的 --requester 一樣；要自己開窗口就自己申請一筆"}`,
		},
		{
			err:    &maint.Error{Kind: "upstream", Msg: "approval lookup failed"},
			status: http.StatusBadGateway,
			body:   `{"error":"upstream","message":"approval lookup failed"}`,
		},
	} {
		t.Run(tc.err.Kind, func(t *testing.T) {
			e.rt.Maintenance = refusedMaintenance{err: tc.err}
			Configure(*e.rt)
			w := send(http.MethodPost, "/api/supervisor/leases/restart/acquire", `{"owner":"ops","approval_id":"approval-1"}`, headers)
			var got, want map[string]any
			if err := json.Unmarshal([]byte(tc.body), &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != tc.status || !reflect.DeepEqual(got, want) {
				t.Fatalf("acquire = %d %s, want %d %s", w.Code, w.Body, tc.status, tc.body)
			}
		})
	}
}
