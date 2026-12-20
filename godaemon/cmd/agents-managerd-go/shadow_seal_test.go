package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrupgrade"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

func isolateShadowTestEnv(t *testing.T) {
	t.Helper()
	home, err := os.MkdirTemp(os.TempDir(), "agm-fake-home-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("AM_DATA_DIR", "")
	t.Setenv("TMPDIR", filepath.Dir(t.TempDir()))
}

func TestShadowStartupRequiresAnUnusedExplicitPortBeforeWrites(t *testing.T) {
	isolateShadowTestEnv(t)
	live, root := t.TempDir(), t.TempDir()
	writeToken(t, filepath.Join(live, "config.toml"), "[server]\nlisten = \"0.0.0.0:18776\"\nexternal_access = true\n[share]\nlisten = \"127.0.0.1:18777\"\n[preview]\nproxy_port = 18778\n")
	custom := t.TempDir()
	t.Setenv("AM_DATA_DIR", custom)
	writeToken(t, filepath.Join(custom, "config.toml"), "[preview]\nproxy_port = 18779\n")

	before := wholeTree(t, root)
	for _, tc := range []struct {
		port, errorText string
	}{
		{"", "explicit --port"},
		{"7788", "reserved port 7788"},
		{"7791", "reserved port 7791"},
		{"18776", "18776 reserved by the live configuration"},
		{"18777", "18777 reserved by the live configuration"},
		{"18778", "18778 reserved by the live configuration"},
		{"18779", "18779 reserved by the live configuration"},
	} {
		t.Run(tc.errorText, func(t *testing.T) {
			args := []string{"--shadow-db", db.Path(root), "--data-dir", live, "--shadow-run"}
			if tc.port != "" {
				args = append(args, "--port="+tc.port)
			}
			err := serve(t.Context(), args)
			if err == nil || !strings.Contains(err.Error(), tc.errorText) || !strings.Contains(err.Error(), "--port") {
				t.Fatalf("startup = %v, want %s", err, tc.errorText)
			}
			if after := wholeTree(t, root); !reflect.DeepEqual(before, after) {
				t.Fatalf("refused startup wrote to the shadow: %v", after)
			}
		})
	}
}

func TestShadowStartupRefusesSharedSettingsAndTokens(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink fixtures; symlink creation and dangling-link semantics differ on Windows")
	}
	isolateShadowTestEnv(t)
	for _, tc := range []struct {
		name, file, dir string
		link            func(string, string) error
		createTarget    bool
	}{
		{"settings symlink", "config.toml", "flag", os.Symlink, true},
		{"settings hardlink", "config.toml", "env", os.Link, true},
		{"dangling UI token symlink", shadowUITokenFile, "default", os.Symlink, false},
		{"UI token hardlink", shadowUITokenFile, "flag", os.Link, true},
		{"service token symlink", auth.ServiceTokenPath(serviceTokenIDs[0]), "env", os.Symlink, true},
		{"service token hardlink", auth.ServiceTokenPath(serviceTokenIDs[1]), "flag", os.Link, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := shadowOptions(t)
			root := filepath.Dir(opts.shadowDB)
			dir := opts.dataDir
			switch tc.dir {
			case "default":
				dir = defaultDataDir()
			case "env":
				dir = t.TempDir()
				t.Setenv("AM_DATA_DIR", dir)
			}
			formal := filepath.Join(dir, tc.file)
			if err := os.MkdirAll(filepath.Dir(formal), 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root, "fake-data")
			if tc.createTarget {
				writeToken(t, target, "# fake fixture\n")
			}
			if err := tc.link(target, formal); err != nil {
				t.Fatal(err)
			}
			shadowBefore, formalBefore := wholeTree(t, root), wholeTree(t, dir)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err := serve(ctx, []string{"--shadow-db", opts.shadowDB, "--shadow-run", "--port", "18781", "--data-dir", opts.dataDir})
			if err == nil || !strings.Contains(err.Error(), "正式資料目錄") {
				t.Fatalf("startup = %v", err)
			}
			if !reflect.DeepEqual(shadowBefore, wholeTree(t, root)) || !reflect.DeepEqual(formalBefore, wholeTree(t, dir)) {
				t.Fatal("a rejected start changed fixture files")
			}
		})
	}
}

func shadowRunAPI(t *testing.T, setup func(*core)) (*core, http.Handler, map[string]string) {
	t.Helper()
	c := shadowCore(t, func(o *options) {
		o.shadowRun, o.serveAPI, o.port = true, true, 18781
	})
	t.Cleanup(func() { c.shutdown(nil) })
	if setup != nil {
		setup(c)
	}
	token, err := (shadowToken{dir: c.shadowDir, rel: shadowUITokenFile}).Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !c.loopsStarted || !c.state.Startup.IsReady() {
		t.Fatal("shadow loops did not start")
	}
	return c, shadowHandler(fstest.MapFS{"index.html": {Data: []byte("fixture")}}, c.state.Startup.IsReady),
		map[string]string{"X-AM-Token": token}
}

func TestShadowPreviewKeepsRowsWithoutProbingOrBinding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("preview answers unsupported_on_windows on Windows (WP7a)")
	}
	isolateShadowTestEnv(t)
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	fakePort := listener.Addr().(*net.TCPAddr).Port
	ipv6, err := net.ListenTCP("tcp6", &net.TCPAddr{IP: net.IPv6loopback, Port: fakePort})
	if err == nil {
		defer ipv6.Close()
	} else if !errors.Is(err, syscall.EAFNOSUPPORT) && !errors.Is(err, syscall.EADDRNOTAVAIL) {
		t.Fatal(err)
	}
	pending := "預覽仍在監聽或尚未確認停止。\n連接埠：0\nfake restriction"
	tunnels := &countingTunnels{}
	c, h, ui := shadowRunAPI(t, func(c *core) {
		c.preview.sources.tunnels = tunnels
		seedRunningBot(t, c)
		wireExec(t, c, fmt.Sprintf("INSERT INTO bot_previews (bot_id,host,port,dir,status,started_at,updated_at,source,command) VALUES ('b1','local',%d,'/fixture','running','t','t','attached','fake command')", fakePort))
		wireExec(t, c, "INSERT INTO projects (id,path,label,host,created_at) VALUES ('p2','/fixture','p2','local','t')")
		wireExec(t, c, "INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b2','p2','b2','claude','fake-hook','t')")
		wireExec(t, c, fmt.Sprintf("INSERT INTO bot_previews (bot_id,host,port,dir,status,started_at,updated_at,source,command) VALUES ('b2','fixture-remote',%d,'/fixture','running','t','t','attached','fake command')", fakePort))
		wireExec(t, c, "INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b3','p2','b3','claude','fake-hook-3','t')")
		wireExec(t, c, "INSERT INTO bot_previews (bot_id,host,port,dir,status,error,updated_at,source) VALUES ('b3','local',0,'/fixture','failed',?,'t','spawned')", pending)
	})
	for bot, host := range map[string]string{"b1": "local", "b2": "fixture-remote"} {
		path := "/api/bots/" + bot + "/preview"
		code, out := daemonCall(t, h, http.MethodGet, path, ui, nil)
		if code != http.StatusOK || out["status"] != "running" || out["port"] != float64(fakePort) || out["command"] != "fake command" || out["host"] != host {
			t.Errorf("GET %s = %d %v", path, code, out)
		}
		if code, out := daemonCall(t, h, http.MethodPost, path, ui, map[string]any{"mode": "attach", "port": fakePort}); code != http.StatusConflict || out["reason"] != "preview_unavailable" {
			t.Errorf("POST %s = %d %v", path, code, out)
		}
		if code, out := daemonCall(t, h, http.MethodPost, path+"/ticket", ui, nil); code != http.StatusConflict {
			t.Errorf("ticket %s = %d %v", path, code, out)
		}
		if code, out := daemonCall(t, h, http.MethodDelete, path, ui, nil); code != http.StatusConflict || out["reason"] != "preview_stop_failed" {
			t.Errorf("DELETE %s = %d %v", path, code, out)
		}
		if c.preview.service.StopForBot(t.Context(), bot) {
			t.Errorf("internal stop changed snapshot for %s", bot)
		}
		var status, updated string
		if err := c.conn.QueryRow("SELECT status, updated_at FROM bot_previews WHERE bot_id = ?", bot).Scan(&status, &updated); err != nil || status != "running" || updated != "t" {
			t.Errorf("%s persisted state = %s, %s (%v)", bot, status, updated, err)
		}
	}
	code, out := daemonCall(t, h, http.MethodGet, "/api/bots/b3/preview", ui, nil)
	if code != http.StatusOK || out["status"] != "failed" || out["error"] != pending {
		t.Errorf("pending restriction changed: %d %v", code, out)
	}
	var persisted string
	if err := c.conn.QueryRow("SELECT error FROM bot_previews WHERE bot_id = 'b3'").Scan(&persisted); err != nil || persisted != pending {
		t.Errorf("pending restriction in the DB = %q (%v)", persisted, err)
	}
	env := c.preview.envs.Fallback()
	if got := env.PortState(t.Context(), uint16(fakePort)); got != nil {
		t.Errorf("local preview port state = %t, want unknown", *got)
	}
	if env.PortListening(t.Context(), uint16(fakePort)) || env.PortReleased(t.Context(), 0) {
		t.Error("a snapshot made a local network probe")
	}
	listens := 0
	if c.preview.proxy.Serve(t.Context(), 0, c.opts.port, func() { listens++ }) || listens != 0 {
		t.Error("snapshot started a preview listener")
	}
	if tunnels.opens.Load() != 0 || tunnels.closes.Load() != 0 || c.deny.CallsFor("preview SSH forward") != 0 {
		t.Error("snapshot attempted a preview tunnel")
	}
	if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	conn, acceptErr := listener.Accept()
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(acceptErr, os.ErrDeadlineExceeded) {
		t.Fatalf("fake preview accepted a connection or failed unexpectedly: %v", acceptErr)
	}
}

func TestShadowDeployStatusUsesUnreadableFormatWithoutRunningGit(t *testing.T) {
	isolateShadowTestEnv(t)
	bin := t.TempDir()
	calls := filepath.Join(t.TempDir(), "git-calls")
	t.Setenv("SHADOW_FAKE_GIT_CALLS", calls)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nprintf '%s\\n' called >> \"$SHADOW_FAKE_GIT_CALLS\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	c, h, ui := shadowRunAPI(t, func(c *core) {
		c.deploy.now.LiveSHA = "aabbccdde"
	})
	code, out := daemonCall(t, h, http.MethodGet, "/api/deploy/status", ui, nil)
	if code != http.StatusOK || out["live_sha"] != "aabbccdde" || out["code_changed"] != false || out["behind"] != float64(0) ||
		!reflect.DeepEqual(out["commits"], []any{}) || out["error"] != "目前無法讀取部署版本" || len(out) != 11 {
		t.Errorf("deploy status = %d %v", code, out)
	}
	c.shutdown(nil)
	if hit, err := os.ReadFile(calls); !os.IsNotExist(err) {
		t.Fatalf("fake git ran: %q (%v)", hit, err)
	}
	if _, ok := out["log_path"].(string); !ok || out["log_path"] != filepath.Join(deploynow.AgmDir(c.shadowRoot), deploynow.LogFile) {
		t.Errorf("wrong status log path: %v", out["log_path"])
	}
}

func TestShadowUpdateLogsKeepExternalFilesByteIdentical(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("CLI update answers unsupported_on_windows on Windows (WP7a), superseding the shadow deny-port expectation")
	}
	isolateShadowTestEnv(t)
	for _, tc := range []struct {
		kind, name, done string
	}{
		{"claude", cliupdate.LogFile, "cli_update_done"},
		{"herdr", herdrupgrade.LogFile, herdrupgrade.EventDone},
	} {
		for _, mode := range []string{"symlink", "internal symlink", "hardlink", "regular"} {
			t.Run(tc.kind+"/"+mode, func(t *testing.T) {
				c, h, ui := shadowRunAPI(t, nil)
				log := filepath.Join(c.shadowRoot, tc.name)
				external := filepath.Join(t.TempDir(), "fake-outside")
				original := "untouched fake bytes\x00\xff"
				writeToken(t, external, original)
				if mode == "internal symlink" {
					external = filepath.Join(c.shadowRoot, "unrelated")
					writeToken(t, external, original)
				}
				switch mode {
				case "symlink", "internal symlink":
					target := external
					if mode == "internal symlink" {
						target = filepath.Base(external)
					}
					if err := os.Symlink(target, log); err != nil {
						t.Fatal(err)
					}
				case "hardlink":
					if err := os.Link(external, log); err != nil {
						t.Fatal(err)
					}
				}
				target := "9.9.9"
				c.hostUp.watch.SetSnapshot(upstreamupdate.Status{
					Kind: tc.kind, TargetVersion: &target, HasUpdate: true,
					Hosts: []upstreamupdate.HostDisk{{Host: "local", Behind: true}},
				})
				events := c.bus.Subscribe()
				defer events.Close()
				route := "/api/hosts/local/cli-update"
				body := map[string]any{"kind": tc.kind, "target_version": target}
				if tc.kind == "herdr" {
					route = "/api/hosts/local/herdr-update"
					delete(body, "kind")
				}
				code, out := daemonCall(t, h, http.MethodPost, route, ui, body)
				if code != http.StatusAccepted {
					t.Fatalf("%s = %d %v", route, code, out)
				}
				ctx := testCtx(t)
				for {
					ev, err := events.Recv(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if ev.Kind == tc.done {
						break
					}
				}
				if actual, err := os.ReadFile(external); err != nil || string(actual) != original {
					t.Fatalf("outside bytes changed: %q (%v)", actual, err)
				}
				if mode == "regular" {
					if actual, err := os.ReadFile(log); err != nil || !strings.Contains(string(actual), fmt.Sprint(out["update_id"])) {
						t.Fatalf("the update did not write its own log: %q (%v)", actual, err)
					}
				}
			})
		}
	}
}

func TestShadowExternalAccessAndSocketReadsRemainIsolated(t *testing.T) {
	isolateShadowTestEnv(t)
	c, h, ui := shadowRunAPI(t, nil)
	before := wholeTree(t, c.opts.dataDir)
	if code, out := daemonCall(t, h, http.MethodPut, "/api/settings/external-access", ui, map[string]any{"enabled": true}); code != http.StatusConflict || out["error"] != "external_access_failed" {
		t.Fatalf("shadow enabled external access: %d %v", code, out)
	}
	socket := filepath.Join(t.TempDir(), "fake.sock")
	q := url.Values{"pane_id": {"fake-pane"}, "socket": {socket}}
	code, out := daemonCall(t, h, http.MethodGet, "/api/mem/processes/pane?"+q.Encode(), ui, nil)
	if code != http.StatusBadGateway || c.deny.CallsFor("讀 herdr socket") != 1 {
		t.Errorf("socket request = %d %v, denied calls = %d", code, out, c.deny.CallsFor("讀 herdr socket"))
	}

	if c.hosts.external.Enabled() || !reflect.DeepEqual(wholeTree(t, c.opts.dataDir), before) {
		t.Fatal("external access changed the formal fixture")
	}
}
