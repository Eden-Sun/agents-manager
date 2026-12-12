package preview

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	pv "github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type blockingSpawnEnv struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once

	mu            sync.Mutex
	closed        []string
	closedWithErr bool
	closeEntered  chan struct{}
	closeRelease  chan struct{}
}

func (e *blockingSpawnEnv) Spawn(context.Context, string, string, string) (string, error) {
	e.once.Do(func() { close(e.entered) })
	<-e.release
	return "pane-new", nil
}

func (e *blockingSpawnEnv) PaneAlive(context.Context, string) *bool {
	b := true
	return &b
}

func (e *blockingSpawnEnv) PaneTail(context.Context, string) string { return "" }

func (e *blockingSpawnEnv) ClosePane(ctx context.Context, paneID string) bool {
	if e.closeEntered != nil {
		close(e.closeEntered)
		<-e.closeRelease
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = append(e.closed, paneID)
	if ctx.Err() != nil {
		e.closedWithErr = true
		return false
	}
	return true
}

func TestCancelingAStopRequestStillClosesThePaneAndMarksItOff(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "preview")
	seed := fmt.Sprintf(`
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'p1', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('b1', 'p1', 'b1', 'claude', '%s', '2026-01-01T00:00:00Z', 'user');
INSERT INTO bot_previews (bot_id, host, pane_id, status, updated_at, source) VALUES ('b1', 'local', 'pane-preview', 'running', '2026-01-01T00:00:00Z', 'spawned');
`, botToken)
	_, ro := testdb.Fresh(t, seed)
	store, _ := testdb.ShadowStore(t, seed)
	env := &blockingSpawnEnv{closeEntered: make(chan struct{}), closeRelease: make(chan struct{})}
	proxy, err := pv.NewProxy(stubTunnels{}, openAccess{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := pv.New(pv.Deps{Store: store, Envs: blockingEnvs{env}, Proxy: proxy, Events: noEvents{}, Settings: plainSettings{}, Lifetime: context.Background()})
	if err != nil {
		t.Fatal(err)
	}
	a := &Assembled{Proxy: proxy, Service: svc, Missing: func() string { return "" }}
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(uiToken), Upstream: &upstreamSpy{}})
	t.Cleanup(deps.Reset)
	Install(a)
	t.Cleanup(func() { Reset(a) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodDelete, "/api/bots/b1/preview", nil).WithContext(ctx)
	req.Host = "127.0.0.1:7788"
	req.Header.Set("X-AM-Token", uiToken)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
		done <- w
	}()
	<-env.closeEntered
	cancel()
	close(env.closeRelease)
	w := <-done
	if w.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", w.Code, w.Body)
	}
	env.mu.Lock()
	closed := append([]string(nil), env.closed...)
	closedWithErr := env.closedWithErr
	env.mu.Unlock()
	if len(closed) != 1 || closed[0] != "pane-preview" || closedWithErr {
		t.Fatalf("closed = %v, canceled = %v", closed, closedWithErr)
	}
	out, err := svc.Get(context.Background(), "b1")
	if err != nil || out["status"] != "off" {
		t.Fatalf("state = %v, error = %v", out, err)
	}
}

func (e *blockingSpawnEnv) PortListening(context.Context, uint16) bool { return false }
func (e *blockingSpawnEnv) PortState(context.Context, uint16) *bool    { return nil }
func (e *blockingSpawnEnv) PortReleased(context.Context, uint16) bool  { return true }
func (e *blockingSpawnEnv) ScanServers(context.Context, []string) ([]pv.ViteProc, bool) {
	return nil, true
}
func (e *blockingSpawnEnv) PaneListeners(context.Context, string) ([]pv.Listener, bool) {
	return nil, false
}
func (e *blockingSpawnEnv) RepoKey(context.Context, string) (pv.RepoKey, bool) {
	return pv.RepoKey{}, false
}

type blockingEnvs struct{ env *blockingSpawnEnv }

func (s blockingEnvs) ForRun(context.Context, db.Run) (pv.Env, error) { return s.env, nil }
func (s blockingEnvs) Fallback() pv.Env                               { return s.env }
func (s blockingEnvs) ForBot(context.Context, string) (pv.Env, bool)  { return s.env, true }
func (s blockingEnvs) Remote(string) pv.Env                           { return pv.RemoteEnv{} }

func TestCancelingAStartRequestMidwayStillRegistersOrClosesThePane(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "preview")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vite.config.ts"), []byte("export default {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	seed := fmt.Sprintf(`
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '%s', 'p1', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('b1', 'p1', 'b1', 'claude', '%s', '2026-01-01T00:00:00Z', 'user');
INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES ('r1', 'b1', 'running', 'idle', 'ws-1', 'pane-b1', 'agent', 'test', '2026-01-01T00:00:00Z');
`, dir, botToken)
	_, ro := testdb.Fresh(t, seed)
	store, _ := testdb.ShadowStore(t, seed)
	env := &blockingSpawnEnv{entered: make(chan struct{}), release: make(chan struct{})}
	proxy, err := pv.NewProxy(stubTunnels{}, openAccess{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := pv.New(pv.Deps{Store: store, Envs: blockingEnvs{env}, Proxy: proxy, Events: noEvents{}, Settings: plainSettings{}, Lifetime: context.Background()})
	if err != nil {
		t.Fatal(err)
	}
	a := &Assembled{Proxy: proxy, Service: svc, Missing: func() string { return "" }}
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(uiToken), Upstream: &upstreamSpy{}})
	t.Cleanup(deps.Reset)
	Install(a)
	t.Cleanup(func() { Reset(a) })

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/bots/b1/preview", strings.NewReader("{}"))
	req = req.WithContext(ctx)
	req.Host = "127.0.0.1:7788"
	req.Header.Set("X-AM-Token", uiToken)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
		done <- w
	}()
	<-env.entered
	cancel()
	close(env.release)
	<-done

	out, err := svc.Get(context.Background(), "b1")
	if err != nil {
		t.Fatal(err)
	}
	env.mu.Lock()
	closed := append([]string(nil), env.closed...)
	closedWithErr := env.closedWithErr
	env.mu.Unlock()
	registered := out["pane_id"] == "pane-new"
	cleaned := len(closed) == 1 && closed[0] == "pane-new" && !closedWithErr
	if !registered && !cleaned {
		t.Fatalf("pane neither registered (%v) nor closed cleanly (closed=%v withErr=%v, body=%v)", registered, closed, closedWithErr, out)
	}
}
