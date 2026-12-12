package hostlogin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

type rvIdentities struct{ calls int }

func (f *rvIdentities) Auth(context.Context, string, string, bool) (hostshell.Shell, error) {
	f.calls++
	return hostshell.Shell{}, nil
}

func (f *rvIdentities) Recheck(context.Context, string, string) *bool {
	f.calls++
	v := true
	return &v
}

func (f *rvIdentities) LogoutKind(context.Context, string, string) (hostshell.Shell, error) {
	f.calls++
	return hostshell.Shell{}, nil
}

type rvInstaller struct{ calls int }

func (f *rvInstaller) Start(context.Context, string, string, *string) (map[string]any, error) {
	f.calls++
	return map[string]any{}, nil
}

func (f *rvInstaller) ViaBot(context.Context, string, string, string) (ports.PromptOut, error) {
	f.calls++
	return ports.PromptOut{}, nil
}

type rvPrelogin struct{ calls int }

func (f *rvPrelogin) Run(context.Context, string, string) upstreamupdate.PreloginResult {
	f.calls++
	return upstreamupdate.PreloginResult{}
}

const rvAgmSeed = `
INSERT INTO projects (id, path, label, created_at, mode) VALUES ('pa', '/tmp/pa', 'A', '2026-01-01T00:00:00Z', 'expert');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('bot-p', 'pa', 'p', 'claude', 'tok-p-0123456789abcdef0123456789', '2026-01-01T00:00:00Z');
INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'bot-p', 'pa', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
`

func rvAgmRequest(t *testing.T, h http.Handler, path, body string, values map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(http.MethodPost, path, nil)
	}
	for k, v := range values {
		r.SetPathValue(k, v)
	}
	r.Header.Set("X-AM-Bot-Id", "bot-p")
	r.Header.Set("X-AM-Bot-Token", "tok-p-0123456789abcdef0123456789")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestRvAgmBotCannotTriggerHostLoginActions(t *testing.T) {
	_, ro := testdb.Fresh(t, rvAgmSeed)
	rv := auth.Resolver{DB: ro}
	ids := &rvIdentities{}
	agy := &h12AgyLogout{}
	inst := &rvInstaller{}
	pre := &rvPrelogin{}
	Configure(Runtime{Identities: ids, AgyLogout: agy, Installer: inst, Prelogin: pre})
	t.Cleanup(Reset)

	cases := []struct {
		name   string
		h      http.Handler
		path   string
		body   string
		values map[string]string
	}{
		{"identity login", auth.Middleware(rv)(serve(identityAuth(false))), "/api/hosts/m4p/identities/cc1/login", "", map[string]string{"name": "m4p", "identity": "cc1"}},
		{"identity logout", auth.Middleware(rv)(serve(identityAuth(true))), "/api/hosts/m4p/identities/cc1/logout", "", map[string]string{"name": "m4p", "identity": "cc1"}},
		{"recheck", auth.Middleware(rv)(serve(recheck)), "/api/hosts/m4p/identities/cc1/recheck", "", map[string]string{"name": "m4p", "identity": "cc1"}},
		{"agy logout", auth.Middleware(rv)(serve(agyLogout)), "/api/hosts/m4p/agy/logout", "", map[string]string{"name": "m4p"}},
		{"kind logout", auth.Middleware(rv)(serve(kindLogout)), "/api/hosts/m4p/kinds/claude/logout", "", map[string]string{"name": "m4p", "kind": "claude"}},
		{"install", auth.Middleware(rv)(serve(installTool)), "/api/hosts/m4p/tools/install", `{"kind":"claude"}`, map[string]string{"name": "m4p"}},
	}
	for _, tc := range cases {
		rec := rvAgmRequest(t, tc.h, tc.path, tc.body, tc.values)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "user_only") {
			t.Fatalf("%s: status=%d body=%s, want 403 user_only", tc.name, rec.Code, rec.Body.String())
		}
	}
	if ids.calls != 0 || agy.calls != 0 || inst.calls != 0 {
		t.Fatalf("services must not be called: identities=%d agy=%d installer=%d", ids.calls, agy.calls, inst.calls)
	}
}
