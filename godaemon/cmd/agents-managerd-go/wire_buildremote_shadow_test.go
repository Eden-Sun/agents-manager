package main

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const shadowBuildRemoteToken = "ui-shadow-build-remote-token"

func TestShadowBuildRemoteTestAndInstallFailThroughTheDenyPortWithoutSSH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("remote Cargo answers unsupported_on_windows on Windows (WP7a), superseding the shadow deny-port expectation")
	}
	c := shadowCore(t, nil)
	t.Setenv(deps.P2GroupsEnv, "build-remote")
	hits := 0
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.shadowRoot, UIToken: auth.Fixed(shadowBuildRemoteToken), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		hits++
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	if err := c.hosts.cfg.Update(context.Background(), func(cfg *config.Config) error {
		cfg.Build.Remote.Enabled, cfg.Build.Remote.Host, cfg.Build.Remote.User = true, "builder", "ci"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	passwordPath := filepath.Join(c.shadowRoot, remotecargo.PasswordFileName)
	handler := routes.Handler(http.NotFoundHandler())

	for _, path := range []string{"/api/build/remote/test", "/api/build/remote/install-toolchain"} {
		for _, withPassword := range []bool{true, false} {
			if withPassword {
				if err := os.WriteFile(passwordPath, []byte(remotecargo.TargetOf(config.BuildRemoteCfg{Host: "builder", User: "ci"}).PasswordRecord("pw\n")), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(passwordPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			before := c.deny.Calls()
			r := httptest.NewRequest(http.MethodPost, path, nil)
			r.Header.Set("X-AM-Token", shadowBuildRemoteToken)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusBadGateway {
				t.Fatalf("%s with password=%v: status = %d, want 502: %s", path, withPassword, w.Code, w.Body)
			}
			if !strings.Contains(w.Body.String(), "shadow 模式不對外") {
				t.Fatalf("%s with password=%v: the 502 did not come from the refused host exec: %s", path, withPassword, w.Body)
			}
			if c.deny.Calls() <= before {
				t.Fatalf("%s with password=%v: the host exec port was not asked to run anything (calls %d -> %d)", path, withPassword, before, c.deny.Calls())
			}
		}
	}
	if hits != 0 {
		t.Fatalf("build-remote with the group on must be served by Go, but %d requests went to Rust", hits)
	}
}
