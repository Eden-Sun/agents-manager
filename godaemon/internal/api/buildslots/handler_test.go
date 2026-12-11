package buildslots

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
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

const botSeed = "INSERT INTO projects(id,path,label,created_at) VALUES('p1','/test/p1','p1','t');\nINSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','bot-token','t');\n"

func configure(t *testing.T, groups string, open func(string) (buildcounts.Store, error)) *upstreamSpy {
	t.Helper()
	prevOpen, prevProbe := openStore, probe
	openStore = open
	probe = func(remotecargo.BuildTarget, string) (uint64, uint64, error) {
		return 0, 0, errors.New("no ssh in tests")
	}
	t.Cleanup(func() { openStore, probe = prevOpen, prevProbe })
	t.Setenv(deps.P2GroupsEnv, groups)
	dir, ro := testdb.Fresh(t, botSeed)
	up := &upstreamSpy{}
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(token), Upstream: up})
	t.Cleanup(deps.Reset)
	return up
}

func shadow(t *testing.T) func(string) (buildcounts.Store, error) {
	return func(string) (buildcounts.Store, error) {
		store, _ := testdb.ShadowStore(t, "")
		return store, nil
	}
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

func TestTheUserGetsTheBuildSlotSnapshot(t *testing.T) {
	up := configure(t, group, shadow(t))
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
}

func TestABotCannotReadTheBuildSlots(t *testing.T) {
	up := configure(t, group, shadow(t))
	if w := get("X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "wrong"); w.Code != http.StatusUnauthorized {
		t.Fatal("a bad bot token is unauthorized", w.Code)
	}
	if w := get("X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "bot-token"); w.Code != http.StatusForbidden || up.hits != 0 {
		t.Fatal("an authenticated bot is forbidden on a user-only route", w.Code, up.hits, w.Body.String())
	}
}

func TestWithoutADatabaseTheHandlerGoesToRust(t *testing.T) {
	up := configure(t, group, func(string) (buildcounts.Store, error) {
		t.Fatal("no store is opened without a database")
		return nil, nil
	})
	d := *deps.Current()
	d.DB = nil
	deps.Configure(d)
	w := httptest.NewRecorder()
	getStatus(w, httptest.NewRequest(http.MethodGet, "/api/build-slots", nil))
	if w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatal(w.Code, up.hits)
	}
}

func TestWithTheGroupOffOrNoStoreTheRequestGoesToRust(t *testing.T) {
	up := configure(t, "", shadow(t))
	if w := get("X-AM-Token", token); w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatal("group off", w.Code, up.hits)
	}
	up = configure(t, group, func(string) (buildcounts.Store, error) { return nil, errors.New("no db") })
	if w := get("X-AM-Token", token); w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatal("no store", w.Code, up.hits)
	}
}

func TestTheRealWritePoolServesTheSnapshotWhenTheGroupIsOn(t *testing.T) {
	up := configure(t, group, openStore)
	t.Cleanup(func() { db.CloseSharedRW(deps.Current().DataDir) })
	if w := get("X-AM-Token", token); w.Code != http.StatusOK || up.hits != 0 {
		t.Fatal("group on is served by Go", w.Code, up.hits, w.Body.String())
	}
	t.Setenv(deps.P2GroupsEnv, "")
	if w := get("X-AM-Token", token); w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatal("group off goes to Rust", w.Code, up.hits)
	}
}

func TestTheRouteIsRegisteredUserOnly(t *testing.T) {
	if a, ok := deps.AccessOf(http.MethodGet, "/api/build-slots"); !ok || a != deps.UserOnly {
		t.Fatal(a, ok)
	}
}
