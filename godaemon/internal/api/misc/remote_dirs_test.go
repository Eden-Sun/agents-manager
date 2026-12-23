//go:build unix

package misc

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestLiveDirsReachTheChosenHost(t *testing.T) {
	dir, ro := testdb.Fresh(t, "")
	remoteHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(remoteHome, "work", "repo", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(remoteHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	remoteHome, err := filepath.EvalSymlinks(remoteHome)
	if err != nil {
		t.Fatal(err)
	}
	depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed("ui")})
	t.Cleanup(deps.Reset)
	SetRemoteShell(func(ctx context.Context, host, script string) (string, bool, error) {
		if host != "far" {
			return "", false, nil
		}
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(), "HOME="+remoteHome)
		out, err := cmd.Output()
		return string(out), true, err
	})
	t.Cleanup(func() { SetRemoteShell(nil) })
	h := routes.Handler(http.NotFoundHandler())
	for _, tc := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{"GET", "/api/fs/dirs?host=far&path=~/work", "", 200, `"git":true`},
		{"GET", "/api/fs/dirs?host=far&path=~/.ssh", "", 502, "forbidden directory"},
		{"GET", "/api/fs/dirs?host=gone", "", 404, `"what":"host"`},
		{"POST", "/api/fs/dirs", `{"host":"far","parent":"~/work","name":"new"}`, 200, `"parent":"` + remoteHome + `/work"`},
		{"POST", "/api/fs/dirs", `{"host":"far","parent":"~/work","name":"new"}`, 409, "already exists in ~/work"},
		{"POST", "/api/fs/dirs", `{"host":"far","name":".aws"}`, 502, "forbidden directory"},
		{"POST", "/api/fs/dirs", `{"host":"far","name":"a/b"}`, 400, "one folder at a time"},
		{"POST", "/api/fs/dirs", `{"host":"far"}`, 422, "missing field `name`"},
		{"PUT", "/api/model-mode", `{`, 400, "EOF while parsing"},
		{"PUT", "/api/model-mode", `{}`, 409, "deprecated"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader([]byte(tc.body)))
		req.Header.Set("X-AM-Token", "ui")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s %s %s: %d %s", tc.method, tc.path, tc.body, rec.Code, rec.Body)
		}
	}
	if _, err := os.Stat(filepath.Join(remoteHome, "work", "new")); err != nil {
		t.Error(err)
	}
}
