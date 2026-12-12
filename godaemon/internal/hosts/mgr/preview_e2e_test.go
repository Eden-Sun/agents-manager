//go:build unix

package mgr_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	apipreview "github.com/Eden-Sun/agents-manager/godaemon/internal/api/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	pv "github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type openAccess struct{}

func (openAccess) Guard(next http.Handler) http.Handler { return next }
func (openAccess) Lease(*http.Request) <-chan struct{}  { return nil }

type noEnvs struct{}

func (noEnvs) ForRun(context.Context, db.Run) (pv.Env, error) {
	return nil, errors.New("no herdr env in this test")
}
func (noEnvs) Fallback() pv.Env                              { return pv.RemoteEnv{} }
func (noEnvs) ForBot(context.Context, string) (pv.Env, bool) { return nil, false }
func (noEnvs) Remote(string) pv.Env                          { return pv.RemoteEnv{} }

type noEvents struct{}

func (noEvents) Emit(context.Context, string, map[string]any) {}

type plainSettings struct{}

func (plainSettings) AllowLAN() bool                        { return false }
func (plainSettings) Preview(context.Context) pv.PreviewCfg { return pv.PreviewCfg{} }

func killForwards(dir string) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.pid"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
}

func remoteUpstream(t *testing.T) uint16 {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "remote:%s host=%s", r.URL.RequestURI(), r.Host)
	}))
	t.Cleanup(srv.Close)
	return uint16(srv.Listener.Addr().(*net.TCPAddr).Port)
}

func previewStore(t *testing.T, remote uint16) *db.CoreStore {
	t.Helper()
	store, _ := testdb.ShadowStore(t, fmt.Sprintf(`
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1', '/Users/me/proj', 'p', 'gpu', '2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES ('b1', 'p1', 'b1', 'claude', '[]', 0, 1, 'tok', 'user', '2026-01-01T00:00:00.000Z');
INSERT INTO bot_previews (bot_id, host, port, dir, status, started_at, updated_at, source, pid) VALUES ('b1', 'gpu', %d, '/Users/me/proj', 'running', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z', 'attached', 4100);
`, remote))
	return store
}

func assemblePreview(t *testing.T, m *mgr.Manager, store *db.CoreStore, lifetime context.Context) *apipreview.Assembled {
	t.Helper()
	proxy, err := pv.NewProxy(mgr.Tunnel{M: m}, openAccess{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := pv.New(pv.Deps{Store: store, Envs: noEnvs{}, Proxy: proxy, Events: noEvents{}, Settings: plainSettings{}, Lifetime: lifetime})
	if err != nil {
		t.Fatal(err)
	}
	return &apipreview.Assembled{Proxy: proxy, Service: svc, Missing: func() string { return "" }}
}

func get(h http.Handler, path, cookie string) *http.Response {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Result()
}

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func accepts(port uint16) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))), 500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func goesAway(port uint16) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !accepts(port) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func TestAssembledPreviewProxyReachesTheUpstreamThroughTheSSHForwardAndDropsTheOldOneAfterAReconnect(t *testing.T) {
	ctx := context.Background()
	fwdDir := t.TempDir()
	m, _ := mgr.NewTestManager(t, false, mgr.ServeLocalPing(t))
	t.Setenv("AM_MGR_FWD_DIR", fwdDir)
	t.Cleanup(func() { killForwards(fwdDir) })
	m.Apply([]hosts.HostCfg{mgr.GPUCfg()})
	connected := func() bool { st, _ := m.StatusOf("gpu"); return st.Connected }
	mgr.WaitFor(t, "connected", connected)
	if err := os.WriteFile(mgr.CtlPath(m, "gpu"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	remote := remoteUpstream(t)
	lifetime, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	a := assemblePreview(t, m, previewStore(t, remote), lifetime)
	first, err := a.Proxy.Open(ctx, "b1", "gpu", remote)
	if err != nil {
		t.Fatal(err)
	}
	if first.LocalPort == 0 || first.LocalPort == remote || !accepts(first.LocalPort) {
		t.Fatalf("the forward must listen on its own loopback port: %+v", first)
	}
	h := http.Header{}
	h.Set("Origin", "http://127.0.0.1:7788")
	tk, err := a.Service.Ticket(ctx, "b1", h, "")
	if err != nil {
		t.Fatal(err)
	}
	url := tk["url"].(string)
	enter := get(a.Proxy.Handler(), url[strings.Index(url, pv.EnterPath):], "")
	if enter.StatusCode != http.StatusFound {
		t.Fatal(enter.StatusCode)
	}
	cookie := strings.SplitN(enter.Header.Get("Set-Cookie"), ";", 2)[0]
	resp := get(a.Proxy.Handler(), "/app?x=1", cookie)
	if got := body(t, resp); resp.StatusCode != http.StatusOK || got != fmt.Sprintf("remote:/app?x=1 host=127.0.0.1:%d", remote) {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}

	if ok, msg, known := m.Reconnect(ctx, "gpu"); !known || !ok {
		t.Fatalf("reconnect: %v %q", ok, msg)
	}
	if !goesAway(first.LocalPort) {
		t.Fatal("the master went away; its old forward must be gone with it")
	}
	if err := os.WriteFile(mgr.CtlPath(m, "gpu"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok := a.Proxy.Ensure(ctx, "b1", "gpu", remote); ok == nil || !*ok {
		t.Fatalf("ensure after reconnect: %v", ok)
	}
	second, _ := a.Proxy.Tunnel("b1")
	gen, _ := mgr.Tunnel{M: m}.Generation(ctx, "gpu")
	if second.ID != first.ID || second.Generation != gen || second.Generation <= first.Generation || second.LocalPort == first.LocalPort {
		t.Fatalf("a new generation must reopen on a new port under the same tunnel id: %+v → %+v (gen %d)", first, second, gen)
	}
	resp = get(a.Proxy.Handler(), "/again", cookie)
	if got := body(t, resp); resp.StatusCode != http.StatusOK || got != fmt.Sprintf("remote:/again host=127.0.0.1:%d", remote) {
		t.Fatalf("the cookie keeps working through the new forward: %d %q", resp.StatusCode, got)
	}

	a.Proxy.CloseFor(ctx, "b1")
	if !goesAway(second.LocalPort) {
		t.Fatal("closing the preview must cancel its SSH forward")
	}
	if resp := get(a.Proxy.Handler(), "/gone", cookie); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a closed preview's cookie is dead: %d", resp.StatusCode)
	}
}

func TestAssembleFailsClosedWithoutDeps(t *testing.T) {
	m, _ := mgr.NewTestManager(t, false, mgr.ServeLocalPing(t))
	lifetime, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a := assemblePreview(t, m, previewStore(t, 1), lifetime)
	if a == nil || a.Proxy == nil || a.Service == nil {
		t.Fatal("every dependency present must assemble")
	}
	if _, err := pv.NewProxy(nil, openAccess{}); err == nil {
		t.Fatal("missing tunnels must fail closed")
	}
	if _, err := pv.New(pv.Deps{Envs: noEnvs{}, Proxy: a.Proxy, Events: noEvents{}, Settings: plainSettings{}, Lifetime: lifetime}); err == nil {
		t.Fatal("missing store must fail closed")
	}
}
