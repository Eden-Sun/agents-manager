package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type q7Dropping struct {
	apicore.ConfigWriter
	drop context.CancelFunc
}

func (c q7Dropping) PatchProject(ctx context.Context, id string, p apicore.ProjectPatch) error {
	err := c.ConfigWriter.PatchProject(ctx, id, p)
	c.drop()
	return err
}

func TestAProjectMoveWhoseCallerLeavesAfterTheConfigWriteAlsoMovesTheBots(t *testing.T) {
	c := shadowCore(t, nil)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old, moved := filepath.Join(dir, "old"), filepath.Join(dir, "moved")
	for _, p := range []string{old, moved} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx, drop := context.WithCancel(t.Context())
	defer drop()
	rt := c.api.runtime
	if err := rt.Config.CreateProject(t.Context(), apicore.NewProjectCfg{ID: "q7-p", Path: old, Label: "q7", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	apibotExec(t, c, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,cwd) VALUES('q7-b','q7-p','q7-b','claude','t','t','child','"+filepath.Join(old, "sub")+"')")
	rt.Config = q7Dropping{rt.Config, drop}
	if err := apicore.Configure(rt); err != nil {
		t.Fatal(err)
	}
	deps.Configure(deps.Deps{DB: c.conn, UIToken: auth.Fixed("ui-q7"), Standalone: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core")
	r := httptest.NewRequestWithContext(ctx, http.MethodPatch, "http://127.0.0.1/api/projects/q7-p", strings.NewReader(mustJSON(t, map[string]string{"path": moved})))
	r.Header.Set("X-AM-Token", "ui-q7")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	var project, cwd string
	if err := c.conn.QueryRow("SELECT p.path,b.cwd FROM projects p JOIN bots b ON b.project_id=p.id WHERE p.id='q7-p'").Scan(&project, &cwd); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil || project != moved || cwd != filepath.Join(moved, "sub") {
		t.Fatalf("project %s, bot cwd %s, answer %d %s", project, cwd, w.Code, w.Body)
	}
}
