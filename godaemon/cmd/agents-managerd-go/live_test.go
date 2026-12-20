package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	}
	dir, _ := testdb.Fresh(t, "")
	t.Setenv("AM_DATA_DIR", dir)
	if err := os.WriteFile(config.PathIn(dir), []byte("[server]\nlisten='127.0.0.1:45678'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return options{live: true, dataDir: dir, mode: ports.ModeLive, serveAPI: true, port: 45678, exe: "/test/agents-managerd-go", state: appstate.New("")}
}

func TestLiveCoreAssembly(t *testing.T) {
	opts := liveFixture(t)
	lock, err := db.AcquireDaemonLock(opts.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := buildCoreForTest(t, opts); err == nil {
		c.shutdown(nil)
		t.Fatal("ignored Rust lock")
	}
	if _, err := os.Stat(filepath.Join(opts.dataDir, "ui-token")); !os.IsNotExist(err) {
		t.Fatal("modified locked directory")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := db.AcquireDaemonLock(opts.dataDir); err == nil {
		other.Close()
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
	if err := c.shareRemoveAll(filepath.Join(c.dataRoot(), "not-created-by-request")); err == nil {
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
	lock, err = db.AcquireDaemonLock(opts.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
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
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	if !pathsEqual(c.api.runtime.Attach.DataDir(), dir) || !pathsEqual(c.rt.RuntimeMeta.DataDir(), dir) || !pathsEqual(c.configPath(), cfg) {
		t.Fatal("live config and data directory mixed up")
	}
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
	if c, err := buildCoreForTest(t, opts); err == nil {
		c.shutdown(nil)
		t.Fatal("accepted future schema")
	} else if !strings.Contains(err.Error(), "schema") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(opts.dataDir, "ui-token")); !os.IsNotExist(err) {
		t.Fatal("API opened before schema check")
	}
	if _, err := os.Stat(filepath.Join(opts.dataDir, "daemon.lock")); err != nil {
		t.Fatal(err)
	}
	f, err := db.AcquireDaemonLock(opts.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
}

func TestLiveCoreRejectsMixedModes(t *testing.T) {
	opts := liveFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, arg := range []string{"--shadow-db=", "--shadow-run"} {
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
	c, err := buildCoreForTest(t, opts)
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

func preserveLiveFiles(t *testing.T, dir string) func(started bool) {
	t.Helper()
	for _, name := range []string{"ui-token", "notes", ".agm-core-user/nested/keep", "outbox/test/kept.txt", "bots/test/retained.json"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fake-"+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string][]byte{}
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = data
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return func(started bool) {
		t.Helper()
		for path, want := range files {
			got, err := os.ReadFile(path)
			if err != nil {
				t.Errorf("lost live file: %v", err)
				continue
			}
			if started && (path == db.Path(dir)+"-wal" || path == db.Path(dir)+"-shm") {
				continue
			}
			if path != db.Path(dir) && !bytes.Equal(got, want) {
				t.Errorf("overwrote %s", path)
			}
		}
	}
}

func TestLiveCorePreservesFilesOnClose(t *testing.T) {
	for _, tc := range []struct {
		name          string
		alias, failed bool
	}{
		{"empty", false, false}, {"same-root", true, false}, {"assembly-error", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := liveFixture(t)
			dir := opts.dataDir
			check := preserveLiveFiles(t, dir)
			c, err := buildCoreForTest(t, opts)
			if err != nil {
				t.Fatal(err)
			}
			if c.shadowRoot != "" || c.shadowWork != "" || c.shadowDir != nil {
				t.Error("live assembly owns shadow resources")
			}
			if tc.alias {
				root, err := os.OpenRoot(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				c.shadowRoot, c.shadowWork, c.shadowDir = dir, ".agm-core-user", root
			}
			if !pathsEqual(c.lcRun.run.Base.DataDir, dir) || !pathsEqual(c.rt.RuntimeMeta.DataDir(), dir) || !pathsEqual(deps.Current().DataDir, dir) {
				t.Error("incorrect live data root")
			}
			if _, err := shadowConfigPath(c); err == nil {
				t.Error("live core accepted shadow config")
			}
			if botDir, err := c.rt.RuntimeMeta.BotDir("test"); err != nil || !pathsEqual(botDir, filepath.Join(dir, "bots", "test")) {
				t.Error("incorrect bot directory")
			}
			c.closeShadowResources()
			if err := c.conn.Ping(); err != nil {
				t.Error("shadow cleanup closed live database")
			}
			if tc.failed {
				c.closeResources()
			} else if left := c.shutdown(nil); len(left) != 0 {
				t.Error(left)
			}
			check(true)
			if c.conn.Ping() == nil {
				t.Error("live pool left open")
			}
		})
	}
}

func TestLiveCoreRejectsLinkedDaemonLock(t *testing.T) {
	for name, link := range map[string]func(string, string) error{"hard": os.Link, "symbolic": os.Symlink} {
		t.Run(name, func(t *testing.T) {
			opts := liveFixture(t)
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := link(target, filepath.Join(opts.dataDir, "daemon.lock")); err != nil {
				t.Fatal(err)
			}
			if c, err := buildCoreForTest(t, opts); err == nil {
				c.shutdown(nil)
				t.Fatal("accepted linked daemon.lock")
			}
			if data, err := os.ReadFile(target); err != nil || string(data) != "keep" {
				t.Fatalf("lock target changed: %q, %v", data, err)
			}
		})
	}
}
