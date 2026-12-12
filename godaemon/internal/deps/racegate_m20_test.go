package deps_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var m20ReadEntered = make(chan struct{}, 1)
var m20ReadRelease = make(chan struct{})

func init() {
	deps.RouteGroup("/test/m20race-read", "m20race", deps.UserAndBot, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pool := deps.DB()
		m20ReadEntered <- struct{}{}
		<-m20ReadRelease
		var label string
		if err := pool.QueryRowContext(r.Context(), "SELECT label FROM projects WHERE id = 'p1'").Scan(&label); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(err.Error()))
			return
		}
		_, _ = w.Write([]byte(label))
	}))
}

func m20Seed(label string) string {
	return "INSERT INTO projects(id,path,label,created_at) VALUES('p1','/p','" + label + "','t');"
}

func m20ReplaceDB(t *testing.T, dir, label string) {
	t.Helper()
	fresh, _ := testdb.Fresh(t, m20Seed(label))
	rw, err := sql.Open("sqlite", "file:"+db.Path(fresh)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rw.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	if err := rw.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(db.Path(fresh))
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "restore.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(db.Path(dir) + "-wal")
	_ = os.Remove(db.Path(dir) + "-shm")
	if err := os.Rename(tmp, db.Path(dir)); err != nil {
		t.Fatal(err)
	}
}

func m20WatchedConfigure(t *testing.T, dir string, up http.Handler, swapped chan<- struct{}) (*db.Watched, *sql.DB) {
	t.Helper()
	var watched *db.Watched
	watched = db.OpenWatched(dir, func(pool *sql.DB) {
		deps.FollowPool(watched, pool)
		if swapped != nil {
			select {
			case swapped <- struct{}{}:
			default:
			}
		}
	})
	deps.Configure(deps.Deps{DB: watched.Pool(), UIToken: auth.Fixed(routeToken), Upstream: up, Gate: watched})
	t.Cleanup(func() {
		deps.Reset()
		watched.Close()
	})
	return watched, watched.Pool()
}

func m20SendAsync(ctx context.Context, method, path string) <-chan *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader("payload"))
	r = r.WithContext(ctx)
	r.Host = "127.0.0.1"
	r.Header.Set("X-AM-Token", routeToken)
	out := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
		out <- w
	}()
	return out
}

func TestAReadThatPassedTheGateReadsTheOldPoolAfterAReplace(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "m20race")
	dir, _ := testdb.Fresh(t, m20Seed("v1"))
	up := &m20Rust{}
	swapped := make(chan struct{}, 1)
	watched, _ := m20WatchedConfigure(t, dir, up, swapped)

	out := m20SendAsync(context.Background(), http.MethodGet, "/test/m20race-read")
	<-m20ReadEntered
	m20ReplaceDB(t, dir, "v2")
	if leave, ok := watched.Enter(context.Background()); ok {
		leave()
		t.Fatal("the gate verified a replaced file")
	}
	<-swapped
	m20ReadRelease <- struct{}{}
	w := <-out
	if w.Code != 200 || w.Body.String() != "v1" {
		t.Fatalf("in-flight read after replace = %d %s, want the old pool's v1", w.Code, w.Body)
	}
	if len(up.seen) != 0 {
		t.Fatalf("Rust saw %v", up.seen)
	}
}

type m20SwapUpstream struct {
	seen []string
}

func (u *m20SwapUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/healthz" {
		racepoint.Hit(r.Context(), "m20-probe", "")
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	u.seen = append(u.seen, r.Method+" "+r.URL.Path)
	w.WriteHeader(http.StatusTeapot)
}

func TestAWriteIsRejectedWhenTheFileSwapsDuringTheRustProbe(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "m20write")
	dir, _ := testdb.Fresh(t, m20Seed("v1"))
	up := &m20SwapUpstream{}
	m20WatchedConfigure(t, dir, up, nil)
	m20WriteRan.Store(0)

	ctx, hooks := racepoint.With(context.Background())
	gate := racepoint.NewGate()
	hooks.Arm("m20-probe", "", func(c context.Context) { gate.Hold(c) })

	out := m20SendAsync(ctx, http.MethodPost, "/test/m20write")
	<-gate.Reached()
	m20ReplaceDB(t, dir, "v2")
	gate.Release()
	w := <-out
	if w.Code != http.StatusTeapot || len(up.seen) != 1 || up.seen[0] != "POST /test/m20write" {
		t.Fatalf("write after swap during probe = %d seen=%v", w.Code, up.seen)
	}
	if m20WriteRan.Load() != 0 {
		t.Fatal("the Go write handler ran against the replaced database")
	}
}
