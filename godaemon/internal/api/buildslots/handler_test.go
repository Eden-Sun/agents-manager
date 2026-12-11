package buildslots

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const token = "ui-build-slots-token"

type upstreamSpy struct{ hits int }

func (u *upstreamSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/healthz" {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	u.hits++
	w.WriteHeader(http.StatusTeapot)
}

const botSeed = "INSERT INTO projects(id,path,label,created_at) VALUES('p1','/test/p1','p1','t');\nINSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','bot-token','t');\nINSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES ('stale', 'tok', NULL, 'test', 'local', 'held', '2020-01-01T00:00:00.000Z', '2020-01-01T00:00:00.000Z', '2020-01-01T00:00:01.000Z');\n"

func liveShadowHandle(t *testing.T) (*sql.DB, string) {
	t.Helper()
	live, _ := testdb.Fresh(t, botSeed)
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	return rw, filepath.Dir(shadowPath)
}

func configure(t *testing.T, groups string, shadowMode bool) (*upstreamSpy, *sql.DB) {
	t.Helper()
	t.Setenv(deps.P2GroupsEnv, groups)
	var (
		handle *sql.DB
		dir    string
	)
	if shadowMode {
		handle, dir = liveShadowHandle(t)
	} else {
		dir, handle = testdb.Fresh(t, botSeed)
	}
	up := &upstreamSpy{}
	deps.Configure(deps.Deps{DB: handle, DataDir: dir, UIToken: auth.Fixed(token), Upstream: up})
	t.Cleanup(deps.Reset)
	return up, handle
}

func get(headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/build-slots", nil)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func staleSlots(t *testing.T, h *sql.DB) int {
	t.Helper()
	var n int
	if err := h.QueryRow("SELECT count(*) FROM build_slots WHERE holder = 'stale'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTheShadowHandleIsServedByGo(t *testing.T) {
	up, h := configure(t, group, true)
	w := get("X-AM-Token", token)
	if w.Code != http.StatusOK || up.hits != 0 {
		t.Fatal(w.Code, up.hits, w.Body.String())
	}
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"max_concurrent", "cargo_jobs", "test_threads", "lease_ttl_secs", "active", "slots", "remote", "remote_runs", "total_active", "total_waiting"} {
		if _, ok := v[k]; !ok {
			t.Errorf("missing %s: %v", k, v)
		}
	}
	if staleSlots(t, h) != 0 {
		t.Fatal("the shadow write pool reaps the expired held slot")
	}
}

func TestTheFormalReadOnlyHandleGoesToRustAndWritesNothing(t *testing.T) {
	up, h := configure(t, group, false)
	if w := get("X-AM-Token", token); w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatal(w.Code, up.hits)
	}
	if staleSlots(t, h) != 1 {
		t.Fatal("the live database is never written by Go")
	}
}

func TestWithTheGroupOffTheShadowRequestGoesToRust(t *testing.T) {
	up, h := configure(t, "", true)
	if w := get("X-AM-Token", token); w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatal(w.Code, up.hits)
	}
	if staleSlots(t, h) != 1 {
		t.Fatal("a proxied request writes nothing")
	}
}

func TestABotCannotReadTheBuildSlots(t *testing.T) {
	up, _ := configure(t, group, true)
	if w := get("X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "wrong"); w.Code != http.StatusUnauthorized {
		t.Fatal("a bad bot token is unauthorized", w.Code)
	}
	if w := get("X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "bot-token"); w.Code != http.StatusForbidden || up.hits != 0 {
		t.Fatal("an authenticated bot is forbidden on a user-only route", w.Code, up.hits, w.Body.String())
	}
}

func TestTheRouteIsRegisteredUserOnly(t *testing.T) {
	if a, ok := deps.AccessOf(http.MethodGet, "/api/build-slots"); !ok || a != deps.UserOnly {
		t.Fatal(a, ok)
	}
}

func TestTheHandlerNeverRunsTheLockingCountScript(t *testing.T) {
	if reflect.ValueOf(probe).Pointer() != reflect.ValueOf(buildcounts.ShadowProbe).Pointer() {
		t.Fatal("the Go handler only runs on the shadow handle and must not flock remote slots")
	}
}

func TestWithoutADatabaseTheHandlerGoesToRust(t *testing.T) {
	up, _ := configure(t, group, true)
	d := *deps.Current()
	d.DB = nil
	deps.Configure(d)
	w := httptest.NewRecorder()
	getStatus(w, httptest.NewRequest(http.MethodGet, "/api/build-slots", nil))
	if w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatal(w.Code, up.hits)
	}
}

func TestTheHandlerTellsAnEmptyHomeFromAnUnsetOne(t *testing.T) {
	saved := probe
	t.Cleanup(func() { probe = saved })
	probe = func(remotecargo.BuildTarget, string) (uint64, uint64, error) { return 3, 0, nil }
	home := os.Getenv("HOME")
	for _, c := range []struct {
		set        bool
		hostActive float64
		total      float64
	}{{true, 2, 3}, {false, 3, 4}} {
		t.Setenv("HOME", home)
		_, h := configure(t, group, true)
		if c.set {
			t.Setenv("HOME", "")
		} else {
			t.Setenv("HOME", "x")
			os.Unsetenv("HOME")
		}
		cfg := "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"localhost\"\nremote_root = \"/srv/home-env-" + strconv.FormatBool(c.set) + "\"\n"
		if err := os.WriteFile(config.PathIn(deps.Current().DataDir), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Exec("INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES ('live', 't', NULL, 'test', 'local', 'held', '2099-01-01T00:00:00.000Z', '2099-01-01T00:00:00.000Z', '2099-01-01T00:05:00.000Z')"); err != nil {
			t.Fatal(err)
		}
		w := get("X-AM-Token", token)
		var v map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		row := v["remote"].(map[string]any)["hosts"].([]any)[0].(map[string]any)
		if row["active"] != c.hostActive || v["total_active"] != c.total {
			t.Fatalf("HOME set=%v: Rust var_os deducts the same-machine pool only when HOME is set, even to \"\": %v %v", c.set, row, v["total_active"])
		}
	}
}
