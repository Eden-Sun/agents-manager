package preview

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	pv "github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	uiToken  = "ui-token-for-preview-route-tests-0123"
	botToken = "bot-token-preview-0123456789abcdef01"
	seed     = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'p1', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('b1', 'p1', 'b1', 'claude', '` + botToken + `', '2026-01-01T00:00:00Z', 'user');
INSERT INTO projects (id, path, label, created_at) VALUES ('p2', '/tmp/p2', 'p2', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('b2', 'p2', 'b2', 'claude', 'other-bot-token-0123456789abcdef', '2026-01-01T00:00:00Z', 'user');
`
	ticketPath = "/api/bots/b1/preview/ticket"
)

type openAccess struct{}

func (openAccess) Guard(next http.Handler) http.Handler { return next }
func (openAccess) Lease(*http.Request) <-chan struct{}  { return nil }

type noEnvs struct{}

func (noEnvs) ForRun(context.Context, db.Run) (pv.Env, error) { return nil, errors.New("no env") }
func (noEnvs) Fallback() pv.Env                               { return pv.RemoteEnv{} }
func (noEnvs) ForBot(context.Context, string) (pv.Env, bool)  { return nil, false }
func (noEnvs) Remote(string) pv.Env                           { return pv.RemoteEnv{} }

type noEvents struct{}

func (noEvents) Emit(context.Context, string, map[string]any) {}

type plainSettings struct{}

func (plainSettings) AllowLAN() bool                        { return false }
func (plainSettings) Preview(context.Context) pv.PreviewCfg { return pv.PreviewCfg{} }

type stubTunnels struct{}

func (stubTunnels) Open(context.Context, string, uint16) (uint16, uint64, error) {
	return 0, 0, errors.New("no tunnels in this test")
}
func (stubTunnels) Close(context.Context, string, uint16, uint16) {}
func (stubTunnels) Generation(context.Context, string) (uint64, bool) {
	return 0, false
}

func assemble(t *testing.T, store *db.CoreStore) *Assembled {
	t.Helper()
	proxy, err := pv.NewProxy(stubTunnels{}, openAccess{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := pv.New(pv.Deps{Store: store, Envs: noEnvs{}, Proxy: proxy, Events: noEvents{}, Settings: plainSettings{}, Lifetime: context.Background()})
	if err != nil {
		t.Fatal(err)
	}
	return &Assembled{Proxy: proxy, Service: svc, Missing: func() string { return "" }}
}

func setup(t *testing.T, installed bool) *depstest.Unhandled {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed)
	up := depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(uiToken)})
	if installed {
		store, _ := testdb.ShadowStore(t, seed)
		a := assemble(t, store)
		Install(a)
		t.Cleanup(func() { Reset(a) })
	}
	return up
}

func post(headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, ticketPath, nil)
	r.Host = "127.0.0.1:7788"
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func TestTicketRouteIsUserOnlyAndABotNeverReachesTheServiceOrRust(t *testing.T) {
	up := setup(t, true)
	w := post("X-AM-Bot-Id", "b1", "X-AM-Bot-Token", botToken)
	if w.Code != http.StatusForbidden || w.Body.String() != `{"error":"forbidden","reason":"user_only"}` {
		t.Fatalf("bot = %d %s", w.Code, w.Body)
	}
	if w := post(); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s", w.Code, w.Body)
	}
	if w := post("X-AM-Token", "wrong"); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong ui token = %d %s", w.Code, w.Body)
	}
	if len(up.Seen()) != 0 {
		t.Fatalf("refused requests reached no Go handler: %v", up.Seen())
	}
}

func TestTicketRouteServesTheUserOnlyWhenTheServiceIsInstalled(t *testing.T) {
	cases := []struct {
		name         string
		installed    bool
		wantNotWired bool
	}{
		{"not installed", false, true},
		{"installed", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			up := setup(t, c.installed)
			w := post("X-AM-Token", uiToken)
			if c.wantNotWired {
				const body = `{"error":"unavailable","reason":"not_wired","what":"preview service"}`
				if w.Code != http.StatusServiceUnavailable || w.Body.String() != body || len(up.Seen()) != 0 {
					t.Fatalf("must be answered 503 not_wired by Go, not forwarded: %d %s (unhandled %v)", w.Code, w.Body, up.Seen())
				}
				return
			}
			if w.Code == http.StatusServiceUnavailable || len(up.Seen()) != 0 || w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("must be answered by the Go service: %d %s (unhandled %v)", w.Code, w.Body, up.Seen())
			}
		})
	}
}
