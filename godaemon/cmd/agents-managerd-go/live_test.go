package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func liveFixture(t *testing.T) options {
	t.Helper()
	t.Cleanup(releaseRouteRuntimes)
	t.Setenv("HOME", t.TempDir())
	dir, _ := testdb.Fresh(t, "")
	t.Setenv("AM_DATA_DIR", dir)
	if err := os.WriteFile(config.PathIn(dir), []byte("[server]\nlisten='127.0.0.1:45678'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return options{live: true, dataDir: dir, mode: ports.ModeLive, serveAPI: true, port: 45678, exe: "/test/agents-managerd-go", state: appstate.New("")}
}

func TestLiveCoreAssembly(t *testing.T) {
	opts := liveFixture(t)
	lock, err := os.OpenFile(filepath.Join(opts.dataDir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	flock := func() error { return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
	if err := flock(); err != nil {
		t.Fatal(err)
	}
	if c, err := buildCore(opts); err == nil {
		c.shutdown(nil)
		t.Fatal("ignored Rust lock")
	}
	if _, err := os.Stat(filepath.Join(opts.dataDir, "ui-token")); !os.IsNotExist(err) {
		t.Fatal("modified locked directory")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	c, err := buildCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	if flock() == nil {
		t.Error("Rust can take lock during live run")
	}
	if c.state.Startup.IsReady() || c.rt.Mode != ports.ModeLive || db.IsShadow(c.conn) || deps.Current().DB != c.conn || !deps.Current().Standalone || deps.Current().Refuse != nil {
		t.Error("incorrect live assembly")
	}
	if c.api.runtime.Attach != nil {
		if m, ok := c.api.runtime.Attach.(ports.ModeMarker); !ok || m.PortMode() != ports.ModeLive {
			t.Error("live attachment routed to shadow")
		}
	}
	if err := c.shareRemoveAll(filepath.Join(c.shadowRoot, "not-created-by-request")); err == nil {
		t.Error("unowned live share may be deleted")
	}
	if _, err := c.conn.Exec("UPDATE bots SET cwd=cwd WHERE 0"); err != nil {
		t.Error(err)
	}
	if _, err := db.NewCoreStore(c.conn); err == nil {
		t.Error("shadow store accepted live pool")
	}
	if left := c.shutdown(nil); len(left) != 0 {
		t.Error(left)
	}
	if err := flock(); err != nil {
		t.Fatal(err)
	}
}

func TestLiveCoreRoutes(t *testing.T) {
	opts := liveFixture(t)
	dir := opts.dataDir
	opts.dataDir = t.TempDir()
	cfg := config.PathIn(opts.dataDir)
	if err := os.WriteFile(cfg, []byte("[server]\ndata_dir='../"+filepath.Base(dir)+"'\nlisten='127.0.0.1:45679'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if port, err := livePort(opts.dataDir); err != nil || port != 45679 {
		t.Fatalf("configured port: %d %v", port, err)
	}
	svc := filepath.Join(dir, auth.ServiceTokenPath("daemon-swap"))
	if err := os.MkdirAll(filepath.Dir(svc), 0700); err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string]string{svc: "fake-service", filepath.Join(dir, "ui-token"): "fake-user"} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := buildCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	if err := c.hosts.cfg.Update(context.Background(), func(cfg *config.Config) error { cfg.Server.Listen = "127.0.0.1:45680"; return nil }); err != nil {
		t.Fatal(err)
	}
	if port, err := livePort(opts.dataDir); err != nil || port != 45680 {
		t.Fatalf("config write: %d %v", port, err)
	}
	h := c.liveHandler(fstest.MapFS{})
	request := func(method, path, body, user, service string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Host = "127.0.0.1:45678"
		req.RemoteAddr = "127.0.0.1:43210"
		req.Header.Set("Content-Type", "application/json")
		if user != "" {
			req.Header.Set("X-AM-Token", user)
		}
		if service != "" {
			req.Header.Set("X-AM-Service-Id", "daemon-swap")
			req.Header.Set("X-AM-Service-Token", service)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s %s got %d want %d", method, path, rec.Code, want)
		}
	}
	const route = "/api/drafts/shell:local%2Ffake"
	const body = `{"text":"sample"}`
	request("PUT", route, body, "fake-user", "", 503)
	c.state.Startup.SetReady(true)
	request("GET", "/api/drafts", "", "wrong", "", 401)
	request("PUT", route, body, "wrong", "", 401)
	request("PUT", route, body, "fake-user", "", 200)
	request("GET", "/api/drafts", "", "fake-user", "", 200)
	var text string
	if err := c.conn.QueryRow("SELECT text FROM composer_drafts WHERE key='shell:local/fake'").Scan(&text); err != nil || text != "sample" {
		t.Errorf("missing live write: %v", err)
	}
	const window = "/api/services/daemon-swap/restart-window"
	const invalid = `{"owner":"","commit":""}`
	request("POST", window, invalid, "", "wrong", 401)
	request("POST", window, invalid, "", "fake-service", 400)
}

func TestLiveCoreWrongSchema(t *testing.T) {
	opts := liveFixture(t)
	conn, err := sql.Open("sqlite", db.Path(opts.dataDir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("PRAGMA user_version=2147483647"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if c, err := buildCore(opts); err == nil {
		c.shutdown(nil)
		t.Fatal("accepted future schema")
	} else if !strings.Contains(err.Error(), "schema") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(opts.dataDir, "ui-token")); !os.IsNotExist(err) {
		t.Fatal("API opened before schema check")
	}
	f, err := os.Open(filepath.Join(opts.dataDir, "daemon.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
}

func TestLiveCoreRejectsMixedModes(t *testing.T) {
	opts := liveFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, arg := range []string{"--shadow-db=", "--shadow-run", "--upstream=http://invalid.test", "--web=upstream"} {
		if err := serve(ctx, []string{"--live", "--data-dir", opts.dataDir, arg}); err == nil || !strings.Contains(err.Error(), "--live") {
			t.Fatalf("%s: %v", arg, err)
		}
	}
	if _, err := os.Stat(filepath.Join(opts.dataDir, "daemon.lock")); !os.IsNotExist(err) {
		t.Fatal("opened live directory for mixed modes")
	}
}

func TestLiveCoreStoreBoundary(t *testing.T) {
	opts := liveFixture(t)
	c, err := buildCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	ctx := context.Background()
	if _, err := config.OpenShadowStore(ctx, config.PathIn(opts.dataDir), c.rt.LocalFS); !errors.Is(err, config.ErrLivePath) {
		t.Errorf("shadow accepted live config: %v", err)
	}
	missing := config.PathIn(t.TempDir())
	if _, err := config.OpenLiveStore(ctx, missing, c.rt.LocalFS); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("recreated missing config: %v", err)
	}
	change, err := c.hosts.cfg.Change(ctx, func(cfg *config.Config) error { cfg.Server.Listen = "127.0.0.1:45681"; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := c.hosts.cfg.Undo(ctx, change); err != nil {
		t.Fatal(err)
	}
	if p, err := livePort(opts.dataDir); err != nil || p != 45678 {
		t.Fatalf("undo live config: %v %v", p, err)
	}
}

func TestLiveCoreLeavesShadowIsolated(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	t.Run("replay", func(t *testing.T) {
		opts := shadowOptions(t)
		t.Setenv("AM_DATA_DIR", opts.dataDir)
		opts.serveAPI = true
		c, err := buildCoreForTest(t, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer c.shutdown(nil)
		if c.closeLive != nil || !db.IsShadow(c.conn) || deps.Current().Live || deps.Current().Refuse == nil || c.rt.Mode != ports.ModeReplay {
			t.Fatal("shadow mode selected live resources")
		}
		if got := effectsInWiring(c, "core.liveHTTP", "main.liveHTTP", "hostexec.Port", "hostexec.SSH", "hostexec.Stdio", "webpush.HTTPSender", "herdrport.Port", "memproc.LivePaneProbe", "paneidentity.LiveProcEnv", "judge.LiveLLM", "deploynow.ExecGit", "deploynow.LiveActions", "main.liveHerdrRoutes"); len(got) != 0 {
			t.Fatalf("live effects in shadow: %v", got)
		}
		if c.deny.Calls() != 0 {
			t.Fatalf("outbound calls during shadow assembly: %d", c.deny.Calls())
		}
		for _, name := range []string{"daemon.lock", "ui-token", "config.toml"} {
			if _, err := os.Stat(filepath.Join(opts.dataDir, name)); !os.IsNotExist(err) {
				t.Errorf("shadow touched %s", name)
			}
		}
	})
}
