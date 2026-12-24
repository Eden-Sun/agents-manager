package preview

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeEnv struct {
	mu            sync.Mutex
	spawned       [][3]string
	alive         map[string]bool
	listening     map[uint16]bool
	closed        []string
	tail          string
	next          atomic.Uint32
	vites         []ViteProc
	repos         map[string]RepoKey
	paneListeners map[string][]Listener

	spawnFails          atomic.Bool
	unresolvable        atomic.Bool
	closeFails          atomic.Bool
	closeAttempts       atomic.Int64
	scanFails           atomic.Bool
	portUnknown         atomic.Bool
	loopbackUnreachable atomic.Bool
	paneListenersFails  atomic.Bool
	scanEntered         chan struct{}
	scanRelease         chan struct{}
}

func newFakeEnv() *fakeEnv {
	return &fakeEnv{alive: map[string]bool{}, listening: map[uint16]bool{}, repos: map[string]RepoKey{}, paneListeners: map[string][]Listener{}}
}

func (f *fakeEnv) listen(p uint16)   { f.mu.Lock(); f.listening[p] = true; f.mu.Unlock() }
func (f *fakeEnv) unlisten(p uint16) { f.mu.Lock(); delete(f.listening, p); f.mu.Unlock() }
func (f *fakeEnv) killPane(p string) { f.mu.Lock(); delete(f.alive, p); f.mu.Unlock() }
func (f *fakeEnv) vite(pid int32, port uint16, cwd string) {
	f.server(pid, port, cwd, "vite")
}
func (f *fakeEnv) server(pid int32, port uint16, cwd, kind string) {
	f.mu.Lock()
	f.vites = append(f.vites, ViteProc{pid, port, cwd, kind})
	f.mu.Unlock()
	f.listen(port)
}
func (f *fakeEnv) paneListens(pane string, port uint16) { f.paneListensOn(pane, Loopback, port) }
func (f *fakeEnv) paneListensOn(pane, addr string, port uint16) {
	f.mu.Lock()
	f.paneListeners[pane] = append(f.paneListeners[pane], Listener{addr, port})
	f.mu.Unlock()
	f.listen(port)
}
func (f *fakeEnv) repo(dir, common, origin string) {
	f.mu.Lock()
	f.repos[dir] = rk(common, origin)
	f.mu.Unlock()
}
func (f *fakeEnv) viteExits(port uint16) {
	f.mu.Lock()
	kept := f.vites[:0]
	for _, v := range f.vites {
		if v.Port != port {
			kept = append(kept, v)
		}
	}
	f.vites = kept
	f.mu.Unlock()
	f.unlisten(port)
}
func (f *fakeEnv) spawns() [][3]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][3]string(nil), f.spawned...)
}
func (f *fakeEnv) closedPanes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.closed...)
}
func (f *fakeEnv) isAlive(p string) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.alive[p] }
func (f *fakeEnv) hasVite(pid int32) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.vites {
		if v.PID == pid {
			return true
		}
	}
	return false
}
func (f *fakeEnv) isListening(p uint16) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.listening[p] }
func (f *fakeEnv) setTail(s string)          { f.mu.Lock(); f.tail = s; f.mu.Unlock() }
func (f *fakeEnv) clearVites()               { f.mu.Lock(); f.vites = nil; f.mu.Unlock() }

func (f *fakeEnv) Spawn(_ context.Context, target, cwd, cmd string) (string, error) {
	if f.spawnFails.Load() {
		return "", errors.New("herdr refused")
	}
	id := fmt.Sprintf("prev-%d", f.next.Add(1)-1)
	f.mu.Lock()
	f.spawned = append(f.spawned, [3]string{target, cwd, cmd})
	f.alive[id] = true
	f.mu.Unlock()
	return id, nil
}
func (f *fakeEnv) PaneAlive(_ context.Context, p string) *bool { return boolPtr(f.isAlive(p)) }
func (f *fakeEnv) PaneTail(context.Context, string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tail
}
func (f *fakeEnv) ClosePane(_ context.Context, p string) bool {
	f.closeAttempts.Add(1)
	if f.closeFails.Load() {
		return false
	}
	f.mu.Lock()
	delete(f.alive, p)
	f.closed = append(f.closed, p)
	f.mu.Unlock()
	return true
}
func (f *fakeEnv) PortState(_ context.Context, p uint16) *bool {
	if f.portUnknown.Load() {
		return nil
	}
	return boolPtr(f.isListening(p))
}
func (f *fakeEnv) PortListening(_ context.Context, p uint16) bool {
	return !f.loopbackUnreachable.Load() && f.isListening(p)
}
func (f *fakeEnv) PortReleased(ctx context.Context, p uint16) bool {
	s := f.PortState(ctx, p)
	return s != nil && !*s
}
func (f *fakeEnv) ScanServers(context.Context, []string) ([]ViteProc, bool) {
	if f.scanEntered != nil {
		select {
		case f.scanEntered <- struct{}{}:
		case <-f.scanRelease:
		}
		<-f.scanRelease
	}
	if f.scanFails.Load() {
		return nil, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ViteProc{}, f.vites...), true
}
func (f *fakeEnv) PaneListeners(_ context.Context, p string) ([]Listener, bool) {
	if f.paneListenersFails.Load() {
		return nil, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Listener{}, f.paneListeners[p]...), true
}
func (f *fakeEnv) RepoKey(_ context.Context, dir string) (RepoKey, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, ok := f.repos[dir]
	return k, ok
}

type fakeEnvs struct{ f *fakeEnv }

func (e fakeEnvs) ForRun(context.Context, db.Run) (Env, error) {
	if e.f.unresolvable.Load() {
		return nil, upstreamErr("no Herdr session is available (test)")
	}
	return e.f, nil
}
func (e fakeEnvs) Fallback() Env { return e.f }
func (e fakeEnvs) ForBot(context.Context, string) (Env, bool) {
	if e.f.unresolvable.Load() {
		return nil, false
	}
	return e.f, true
}
func (e fakeEnvs) Remote(string) Env { return e.f }

type fakeEvents struct{ seq atomic.Uint64 }

func (e *fakeEvents) Emit(context.Context, string, map[string]any) { e.seq.Add(1) }

type fakeSettings struct {
	lan atomic.Bool
	mu  sync.Mutex
	cfg PreviewCfg
}

func (s *fakeSettings) AllowLAN() bool { return s.lan.Load() }
func (s *fakeSettings) Preview(context.Context) PreviewCfg {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

type rig struct {
	t          *testing.T
	ctx        context.Context
	store      *db.CoreStore
	svc        *Service
	fake       *fakeEnv
	tunnel     *fakeTunnel
	events     *fakeEvents
	settings   *fakeSettings
	dir        string
	shadowPath string
	repo       string
	projectID  string
}

func seedSQL(projectID, repo string) string {
	return fmt.Sprintf("INSERT INTO projects (id, path, label, host, created_at) VALUES ('%s', '%s', 'test', 'local', '%s');",
		projectID, strings.ReplaceAll(repo, "'", "''"), db.Now())
}

func newRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	return newSerialRig(t)
}

func newSerialRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "web", "vite.config.ts"), []byte("export default {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	pid := db.NewULID()
	store, shadowPath := testdb.ShadowStore(t, seedSQL(pid, repo))
	r := &rig{t: t, store: store, shadowPath: shadowPath, fake: newFakeEnv(), tunnel: &fakeTunnel{}, events: &fakeEvents{}, settings: &fakeSettings{}, dir: dir, repo: repo, projectID: pid}
	r.svc = r.newService()
	return r
}

func (r *rig) newService() *Service {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.ctx = context.Background()
	proxy, err := NewProxy(r.tunnel, &passAccess{})
	if err != nil {
		r.t.Fatal(err)
	}
	svc, err := New(Deps{Store: r.store, Envs: fakeEnvs{r.fake}, Proxy: proxy, Events: r.events, Settings: r.settings, Lifetime: ctx})
	if err != nil {
		r.t.Fatal(err)
	}
	svc.autoWatch = false
	svc.poll = 50 * time.Millisecond
	svc.runningPoll = 100 * time.Millisecond
	svc.rechecks = NewRechecks(0)
	r.t.Cleanup(func() { cancel(); svc.Wait() })
	return svc
}

func (r *rig) exec(q string, args ...any) {
	r.t.Helper()
	if err := r.store.Write(context.Background(), func(c db.CoreConn) error {
		_, err := c.ExecContext(context.Background(), q, args...)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) rawExec(q string) {
	r.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+r.shadowPath+"?_pragma=busy_timeout(10000)")
	if err != nil {
		r.t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(q); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) scalar(q string, args ...any) string {
	r.t.Helper()
	var out string
	if err := r.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(context.Background(), q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&out)
		}
		return rows.Err()
	}); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *rig) bot(name string) string {
	return r.botIn(r.projectID, name)
}

func (r *rig) botIn(projectID, name string) string {
	r.t.Helper()
	id := db.NewULID()
	r.exec("INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES (?,?,?,'claude','[]',0,1,'tok','user',?)", id, projectID, name, db.Now())
	return id
}

func (r *rig) fakeRun(botID string) {
	r.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES (?,?,'running','idle','ws-1',?, 'agent', 'test', ?)", db.NewULID(), botID, "pane-"+botID, db.Now())
}

func (r *rig) runningBot(name string) string {
	id := r.bot(name)
	r.fakeRun(id)
	return id
}

func (r *rig) row(botID string) *Row {
	r.t.Helper()
	got, err := loadRow(context.Background(), r.store, botID)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *rig) status(botID string) string {
	r.t.Helper()
	got := r.row(botID)
	if got == nil {
		r.t.Fatal("no row")
	}
	return got.Status
}

func (r *rig) webDir() string { return filepath.Join(r.repo, "web") }

func (r *rig) start(botID string, req StartReq) map[string]any {
	r.t.Helper()
	b, err := r.svc.Start(r.ctx, botID, req)
	if err != nil {
		r.t.Fatal(err)
	}
	return js(r.t, b)
}

func (r *rig) startErr(botID string, req StartReq) error {
	r.t.Helper()
	_, err := r.svc.Start(r.ctx, botID, req)
	if err == nil {
		r.t.Fatal("expected an error")
	}
	return err
}

func (r *rig) get(botID string) map[string]any {
	r.t.Helper()
	b, err := r.svc.Get(r.ctx, botID)
	if err != nil {
		r.t.Fatal(err)
	}
	return js(r.t, b)
}

func (r *rig) stop(botID string) map[string]any {
	r.t.Helper()
	b, err := r.svc.Stop(r.ctx, botID)
	if err != nil {
		r.t.Fatal(err)
	}
	return js(r.t, b)
}

func (r *rig) stateMap() map[string]any {
	r.t.Helper()
	m, err := StateMap(context.Background(), r.store)
	if err != nil {
		r.t.Fatal(err)
	}
	return js(r.t, m)
}

func (r *rig) backdateStart(botID string) {
	r.exec("UPDATE bot_previews SET started_at = ? WHERE bot_id = ?", time.Now().Add(-61*time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), botID)
}

func writePkg(t *testing.T, dir string, dev string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	scripts := ""
	if dev != "" {
		scripts = `"dev": "` + dev + `"`
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts": {`+scripts+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

func js(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func jsv(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func sameJSON(t *testing.T, got, want any) {
	t.Helper()
	if g, w := jsv(t, got), jsv(t, want); !reflect.DeepEqual(g, w) {
		t.Fatalf("got %v\nwant %v", g, w)
	}
}

func reason(t *testing.T, err error) string {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		t.Fatalf("expected a conflict, got %v", err)
	}
	s, _ := lc.Body["reason"].(string)
	return s
}

func isBad(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcBad
}

func eventually(t *testing.T, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func req(mode string, port uint16, dir string) StartReq {
	r := StartReq{Mode: &mode}
	if port != 0 {
		r.Port = &port
	}
	if dir != "" {
		r.Dir = &dir
	}
	return r
}

func pid32(v int32) *int32 { return &v }
