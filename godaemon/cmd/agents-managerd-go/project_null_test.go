package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
)

type projectNullSources struct{ apiStateSources }

func (projectNullSources) Config(context.Context) (stateview.Config, error) {
	return stateview.Config{}, nil
}

func (projectNullSources) Top(context.Context) (stateview.Top, error) {
	return stateview.Top{}, nil
}

func (projectNullSources) StaleHosts() map[string]bool { return map[string]bool{} }

func TestProjectNullClearsConfigAndDatabase(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	const id = "project-null-test"
	if err := c.hosts.project.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := config.NewProject(t.TempDir(), "project")
		p.ID = new(string)
		*p.ID = id
		cfg.Projects = append(cfg.Projects, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rt := c.api.runtime
	rt.Config = apiConfigWriter{c}
	rt.Views = stateview.Views{Builder: stateview.Builder{Store: c.store, Sources: projectNullSources{apiStateSources{c}}}, Baseline: apiStateSources{c}}
	if err := apicore.Configure(rt); err != nil {
		t.Fatal(err)
	}
	deps.Configure(deps.Deps{DB: c.conn, UIToken: auth.Fixed("project-null-token"), Standalone: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core")
	handler := routes.Handler(http.NotFoundHandler())
	patch := func(body string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPatch, "/api/projects/"+id, strings.NewReader(body))
		r.Header.Set("X-AM-Token", "project-null-token")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("patch %s: %d %s", body, w.Code, w.Body.String())
		}
	}
	check := func(handoff, policy bool) {
		t.Helper()
		cfg, err := c.hosts.cfg.Get()
		if err != nil {
			t.Fatal(err)
		}
		p := findProject(&cfg, id)
		if p == nil {
			t.Fatal("missing project")
		}
		if (p.HandedOffTo != nil) != handoff || (len(p.RolePolicy) > 0) != policy {
			t.Fatalf("config handoff=%v policy=%v", p.HandedOffTo, p.RolePolicy)
		}
		var h sql.NullString
		var rp string
		if err := c.conn.QueryRow("SELECT handed_off_to, role_policy_json FROM projects WHERE id=?", id).Scan(&h, &rp); err != nil {
			t.Fatal(err)
		}
		if h.Valid != handoff || (rp != "{}") != policy {
			t.Fatalf("db handoff=%v policy=%s", h, rp)
		}
		raw, err := os.ReadFile(c.hosts.cfg.Path())
		if err != nil {
			t.Fatal(err)
		}
		var disk config.Config
		if _, err := toml.Decode(string(raw), &disk); err != nil {
			t.Fatal(err)
		}
		p = findProject(&disk, id)
		if p == nil || (p.HandedOffTo != nil) != handoff || (len(p.RolePolicy) > 0) != policy {
			t.Fatalf("on disk project: %+v", p)
		}
	}
	patch(`{"handed_off_to":"host-b","role_policy":{"manager":{"keep_warm":true}}}`)
	check(true, true)
	patch(`{}`)
	check(true, true)
	patch(`{"handed_off_to":null}`)
	check(false, true)
	patch(`{"role_policy":null}`)
	check(false, false)
	patch(`{"role_policy":{"manager":{"keep_warm":true}}}`)
	patch(`{"role_policy":{}}`)
	check(false, false)
	r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	r.Header.Set("X-AM-Token", "project-null-token")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var state struct {
		Projects []struct {
			ID          string          `json:"id"`
			HandedOffTo json.RawMessage `json:"handed_off_to"`
		} `json:"projects"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil || len(state.Projects) != 1 || state.Projects[0].ID != id || string(state.Projects[0].HandedOffTo) != "null" {
		t.Fatalf("GET state: %d %s", w.Code, w.Body.String())
	}
}
