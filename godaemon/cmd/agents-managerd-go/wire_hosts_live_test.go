package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	apibuildslots "github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildslots"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/consolebalance"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type listenRecorder struct {
	mu    sync.Mutex
	addrs []netip.AddrPort
	real  map[netip.AddrPort]string
}

func (r *listenRecorder) listen(_ context.Context, addr netip.AddrPort, _ bool) (net.Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.real == nil {
		r.real = map[netip.AddrPort]string{}
	}
	r.addrs = append(r.addrs, addr)
	r.real[addr] = ln.Addr().String()
	r.mu.Unlock()
	return ln, nil
}

func (r *listenRecorder) realAddr(port uint16) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for ap, real := range r.real {
		if ap.Port() == port {
			return real
		}
	}
	return ""
}

func (r *listenRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.addrs)
}

func externalFixture(c *core) *listenRecorder {
	rec := &listenRecorder{}
	c.outbound.listen = rec.listen
	c.outbound.interfaces = func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("10.9.8.7")}, nil }
	c.outbound.previewLoopback = func(context.Context, uint16) bool { return true }
	return rec
}

func TestLiveExternalAccessLoadsThePersistedSettingAndRegistersTheRefreshLoop(t *testing.T) {
	var rec *listenRecorder
	c := liveHostCore(t, "[server]\nexternal_access = true", func(c *core) { rec = externalFixture(c) })
	if !hasLoop(c, externalRefreshLoopName) {
		t.Fatal("live assembly must register the external interface refresh loop")
	}
	if err := recoverStep(t, c, "external-access-start").run(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.state.Stop)
	if !c.hosts.external.Enabled() {
		t.Fatal("persisted external_access=true must start the external listeners")
	}
	if rec.count() == 0 {
		t.Fatal("no external listener was bound")
	}
}

func TestLiveExternalAccessStaysOffWhenTheSettingIsOffAndSeedsAnUnsetOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("removing the live DB file while the testdb pool holds it open fails on Windows")
	}
	for name, tc := range map[string]struct {
		config  string
		keepDB  bool
		uiToken bool
		exe     string
		want    bool
	}{
		"unset with sqlite3":       {"", true, false, "/test/agents-managerd-go", true},
		"unset with ui-token only": {"", false, true, "/test/agents-managerd-go", true},
		"unset on fresh dir":       {"", false, false, "/test/agents-managerd-go", false},
		"unset in app bundle":      {"", true, false, "/Applications/AG Man.app/Contents/MacOS/agents-managerd", false},
		"explicit on on fresh dir": {"[server]\nexternal_access = true", false, false, "/Applications/AG Man.app/Contents/MacOS/agents-managerd", true},
		"explicit off on existing": {"[server]\nexternal_access = false", true, true, "/test/agents-managerd-go", false},
	} {
		t.Run(name, func(t *testing.T) {
			var rec *listenRecorder
			c := liveHostCore(t, tc.config, func(c *core) {
				rec = externalFixture(c)
			}, func(opts *options) {
				opts.exe = tc.exe
				if !tc.keepDB {
					if err := os.Remove(db.Path(opts.dataDir)); err != nil {
						t.Fatal(err)
					}
				}
				if tc.uiToken {
					if err := os.WriteFile(filepath.Join(opts.dataDir, "ui-token"), []byte("seed-tok"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			})
			if err := recoverStep(t, c, "external-access-start").run(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(c.state.Stop)
			if got := c.hosts.external.Enabled(); got != tc.want {
				t.Fatalf("enabled = %v, want %v (existingInstall=%v)", got, tc.want, c.opts.existingInstall)
			}
			cfg, err := c.hosts.cfg.Get()
			if err != nil || cfg.Server.ExternalAccess == nil || *cfg.Server.ExternalAccess != tc.want {
				t.Fatalf("the decision must be persisted, got %v err=%v", cfg.Server.ExternalAccess, err)
			}
			if tc.want && rec.count() == 0 {
				t.Fatal("an enabled setting must bind external listeners")
			}
			if !tc.want && rec.count() != 0 {
				t.Fatal("a disabled setting must not bind external listeners")
			}
		})
	}
}

func TestLiveRefreshLoopRebindsAfterTheStartupAttemptFailed(t *testing.T) {
	failing := true
	c := liveHostCore(t, "[server]\nexternal_access = true", func(c *core) {
		externalFixture(c)
		c.outbound.interfaces = func() ([]netip.Addr, error) {
			if failing {
				return nil, context.DeadlineExceeded
			}
			return []netip.Addr{netip.MustParseAddr("10.9.8.7")}, nil
		}
	})
	if err := recoverStep(t, c, "external-access-start").run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.hosts.external.Enabled() {
		t.Fatal("startup with no interface list must not enable")
	}
	failing = false
	var refresh loop
	for _, l := range c.loops {
		if l.name == externalRefreshLoopName {
			refresh = l
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { refresh.run(ctx); close(done) }()
	deadline := time.Now().Add(15 * time.Second)
	for !c.hosts.external.Enabled() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
	c.state.Stop()
	if !c.hosts.external.Enabled() {
		t.Fatal("the refresh loop never retried the failed startup")
	}
}

func TestShadowAssemblyHasNoExternalAccess(t *testing.T) {
	c := shadowCore(t, nil)
	if hasLoop(c, externalRefreshLoopName) {
		t.Fatal("shadow must not register the external refresh loop")
	}
	_ = recoverStep(t, c, "external-access-start").run(context.Background())
	if c.hosts.external.Enabled() {
		t.Fatal("shadow must never enable external access")
	}
	rec := httptest.NewRecorder()
	c.externalPortHandler(c.opts.port).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("shadow external management handler = %d, want 404", rec.Code)
	}
}

func TestLiveExternalManagementServesGoRoutesWithGuardAndPreviewStaysSeparate(t *testing.T) {
	var rec *listenRecorder
	c := liveHostCore(t, "[server]\nexternal_access = true", func(c *core) {
		rec = externalFixture(c)
	})
	token, err := deps.Current().UIToken.Current()
	if err != nil {
		t.Fatal(err)
	}
	c.state.Startup.SetReady(true)

	if err := recoverStep(t, c, "external-access-start").run(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.state.Stop)

	mgmtAddr := rec.realAddr(c.opts.port)
	previewAddr := rec.realAddr(7800)
	if mgmtAddr == "" || previewAddr == "" {
		t.Fatalf("expected both external listeners, got mgmt=%q preview=%q", mgmtAddr, previewAddr)
	}

	doReq := func(addr, path, host, origin, tok string) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if tok != "" {
			req.Header.Set("X-AM-Token", tok)
		}
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}

	code, hdr, body := doReq(mgmtAddr, "/api/settings/external-access", "10.9.8.7:45678", "http://10.9.8.7:45678", token)
	if code != http.StatusOK || hdr.Get(deps.ServedByHeader) != "go" {
		t.Fatalf("external management API = %d hdr=%v body=%s", code, hdr, body)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil || parsed["enabled"] != true {
		t.Fatalf("unexpected external-access body %q: %v", body, err)
	}

	if code, _, _ := doReq(mgmtAddr, "/api/settings/external-access", "10.9.8.7:45678", "http://10.9.8.7:45678", ""); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated external API = %d, want 401", code)
	}

	if code, _, body := doReq(mgmtAddr, "/api/settings/external-access", "10.9.8.7:45678", "https://evil.example", token); code != http.StatusForbidden || !strings.Contains(body, "bad origin") {
		t.Fatalf("bad origin = %d %s, want 403 bad origin", code, body)
	}

	if code, hdr, body := doReq(mgmtAddr, "/", "10.9.8.7:45678", "", ""); code == http.StatusNotFound || hdr.Get(deps.ServedByHeader) != "go" {
		t.Fatalf("external management UI = %d hdr=%v body=%s", code, hdr, body)
	}

	if code, _, body := doReq(previewAddr, "/api/settings/external-access", "10.9.8.7:7800", "", token); code != http.StatusUnauthorized || !strings.Contains(body, "預覽授權") {
		t.Fatalf("preview port must route to preview proxy, got %d %s", code, body)
	}

	wsHeaders := http.Header{"Origin": []string{"http://10.9.8.7:45678"}}
	conn, resp, err := websocket.Dial(testCtx(t), "ws://"+mgmtAddr+"/ws?since=0&token="+token, &websocket.DialOptions{
		Host:       "10.9.8.7:45678",
		HTTPHeader: wsHeaders,
	})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("external ws dial failed (status=%d): %v", status, err)
	}
	defer func() { _ = conn.CloseNow() }()

	unlock, err := c.hosts.external.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = c.hosts.external.Disable(context.Background())
	unlock()
	if err != nil {
		t.Fatal(err)
	}

	readCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, _, err := conn.Read(readCtx); err == nil {
		t.Fatal("external websocket must close when external access is disabled")
	}

	recW := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:45678/api/settings/external-access", nil)
	req.RemoteAddr = "10.9.8.9:43210"
	req.Header.Set("X-AM-Token", token)
	c.externalPortHandler(c.opts.port).ServeHTTP(recW, req)
	if recW.Code != http.StatusForbidden || !strings.Contains(recW.Body.String(), "external_access_disabled") {
		t.Fatalf("disabled external management = %d %s", recW.Code, recW.Body.String())
	}

	recHost := httptest.NewRecorder()
	reqHost := httptest.NewRequest(http.MethodGet, "http://10.9.8.7:45678/api/settings/external-access", nil)
	reqHost.RemoteAddr = "10.9.8.9:43210"
	reqHost.Header.Set("X-AM-Token", token)
	c.externalPortHandler(c.opts.port).ServeHTTP(recHost, reqHost)
	if recHost.Code != http.StatusForbidden || !strings.Contains(recHost.Body.String(), "bad origin") {
		t.Fatalf("disabled external host = %d %s", recHost.Code, recHost.Body.String())
	}
}

func TestLivePushSocketEnforcesBothOriginLeaseAndSessionChecks(t *testing.T) {
	t.Run("external allow-lan extra-hosts revoked and startup session", func(t *testing.T) {
		t.Setenv("AM_ALLOWED_HOSTS", "custom.lan.test")
		var rec *listenRecorder
		c := liveHostCore(t, "[server]\nexternal_access = true", func(c *core) {
			rec = externalFixture(c)
		})
		token, err := deps.Current().UIToken.Current()
		if err != nil {
			t.Fatal(err)
		}
		if err := recoverStep(t, c, "external-access-start").run(context.Background()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.state.Stop)
		mgmtAddr := rec.realAddr(c.opts.port)
		if mgmtAddr == "" {
			t.Fatal("missing external management listener")
		}

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if conn, resp, err := websocket.Dial(ctx, "ws://"+mgmtAddr+"/ws?since=0&token="+token, &websocket.DialOptions{
			Host:       "custom.lan.test:45678",
			HTTPHeader: http.Header{"Origin": []string{"http://custom.lan.test:45678"}},
		}); err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
			if conn != nil {
				_ = conn.CloseNow()
			}
			t.Fatalf("ws before startup ready must fail CheckSession with 503, got resp=%v err=%v", resp, err)
		}

		c.state.Startup.SetReady(true)

		if conn, resp, err := websocket.Dial(ctx, "ws://"+mgmtAddr+"/ws?since=0&token="+token, &websocket.DialOptions{
			Host:       "denied.example.com:45678",
			HTTPHeader: http.Header{"Origin": []string{"http://denied.example.com:45678"}},
		}); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			if conn != nil {
				_ = conn.CloseNow()
			}
			t.Fatalf("unlisted host must be rejected with 403, got resp=%v err=%v", resp, err)
		}

		conn, _, err := websocket.Dial(ctx, "ws://"+mgmtAddr+"/ws?since=0&token="+token, &websocket.DialOptions{
			Host:       "custom.lan.test:45678",
			HTTPHeader: http.Header{"Origin": []string{"http://custom.lan.test:45678"}},
		})
		if err != nil {
			t.Fatalf("AM_ALLOWED_HOSTS ws dial failed: %v", err)
		}
		defer func() { _ = conn.CloseNow() }()

		seq, err := c.rt.EventSink.Emit(t.Context(), ports.EventEnvelope{Kind: eventbus.KindProjectChanged, PayloadJSON: `{"n":9}`})
		if err != nil {
			t.Fatal(err)
		}
		wantLivePush(t, conn, eventbus.KindProjectChanged, seq, 9)

		unlock, err := c.hosts.external.Lock(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		err = c.hosts.external.Disable(context.Background())
		unlock()
		if err != nil {
			t.Fatal(err)
		}
		if !c.state.Startup.IsReady() {
			t.Fatal("startup readiness must still be true when testing Revoked")
		}
		readCtx, readCancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer readCancel()
		if _, _, err := conn.Read(readCtx); err == nil {
			t.Fatal("Revoked lease did not close external ws connection")
		}
	})

	t.Run("disabled allow-lan blocks external origin while checksession closes local ws", func(t *testing.T) {
		c := liveHostCore(t, "[server]\nexternal_access = false", func(c *core) {
			externalFixture(c)
		})
		token, err := deps.Current().UIToken.Current()
		if err != nil {
			t.Fatal(err)
		}
		if err := recoverStep(t, c, "external-access-start").run(context.Background()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.state.Stop)
		c.state.Startup.SetReady(true)

		srv := httptest.NewServer(c.liveHandler(fstest.MapFS{}))
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()

		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:45678/ws?since=0&token="+token, nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		req.Header.Set("Origin", "http://10.9.8.7:45678")
		w := httptest.NewRecorder()
		c.events.ws.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "bad origin") {
			t.Fatalf("ws with AllowLAN=false must reject external Origin with 403 bad origin, got %d %s", w.Code, w.Body.String())
		}
		if !access.OriginOK("127.0.0.1:45678", nil, false, nil) {
			t.Fatal("unexpected OriginOK helper behavior")
		}

		localConn, _, err := websocket.Dial(ctx, srv.URL+"/ws?since=0&token="+token, nil)
		if err != nil {
			t.Fatalf("local ws dial failed: %v", err)
		}
		defer func() { _ = localConn.CloseNow() }()
		seq, err := c.rt.EventSink.Emit(t.Context(), ports.EventEnvelope{Kind: eventbus.KindProjectChanged, PayloadJSON: `{"n":4}`})
		if err != nil {
			t.Fatal(err)
		}
		wantLivePush(t, localConn, eventbus.KindProjectChanged, seq, 4)

		c.state.Startup.SetReady(false)
		requireLivePushClosed(t, localConn)
	})
}

func TestLiveEventRefreshHerdrVersionRefreshesInLiveAndSkipsInShadow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local herdr probe uses winenv on Windows (WP4); the fake login-shell probe does not apply")
	}
	t.Run("live", func(t *testing.T) {
		log := portstest.NewCallLog()
		fakeExec := probeLiveExec{portstest.NewFakeHostExecPort(log)}
		c := liveHostCore(t, "", func(c *core) {
			c.rt.HostExec = fakeExec
		})
		c.events.in.RefreshHerdrVersion(context.Background(), hosts.LocalHost)
		got := probeCommand(t, log)
		if got != tools.HerdrCLISh {
			t.Fatalf("live RefreshHerdrVersion probe = %q, want %q", got, tools.HerdrCLISh)
		}
	})

	t.Run("shadow", func(t *testing.T) {
		shadow := shadowCore(t, nil)
		before := shadow.deny.Calls()
		shadow.events.in.RefreshHerdrVersion(context.Background(), hosts.LocalHost)
		if shadow.deny.Calls() != before {
			t.Fatalf("shadow RefreshHerdrVersion must skip without hitting deny port: %d -> %d", before, shadow.deny.Calls())
		}
	})
}

func startFakeLocalHerdr(t *testing.T, sock string) func() []string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var mu sync.Mutex
	var methods []string
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				defer nc.Close()
				dec := json.NewDecoder(nc)
				enc := json.NewEncoder(nc)
				var req struct {
					ID     string `json:"id"`
					Method string `json:"method"`
				}
				for dec.Decode(&req) == nil {
					mu.Lock()
					methods = append(methods, req.Method)
					mu.Unlock()
					var res any
					switch req.Method {
					case "ping":
						res = map[string]any{"version": "0.1.0", "protocol": 1}
					case "session.snapshot":
						res = map[string]any{"snapshot": map[string]any{"session": "am", "workspaces": []any{}, "panes": []any{}}}
					case "agent.list":
						res = map[string]any{"agents": []any{}}
					default:
						res = map[string]any{}
					}
					if err := enc.Encode(map[string]any{"id": req.ID, "result": res}); err != nil {
						return
					}
				}
			}(conn)
		}
	}()
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), methods...)
	}
}

type countBotLock struct {
	ports.BotLock
	mu    sync.Mutex
	locks []ports.BotID
}

func (l *countBotLock) LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error) {
	l.mu.Lock()
	l.locks = append(l.locks, bot)
	l.mu.Unlock()
	return l.BotLock.LockBot(ctx, bot)
}

func (l *countBotLock) count(bot ports.BotID) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, b := range l.locks {
		if b == bot {
			n++
		}
	}
	return n
}

func seedAutostartBot(t *testing.T, c *core, botID string) {
	t.Helper()
	ws := t.TempDir()
	err := c.store.Write(context.Background(), func(q db.CoreConn) error {
		if _, err := q.ExecContext(context.Background(), "INSERT INTO projects(id,path,label,host,created_at) VALUES('p-auto',?,'auto','local','2026-10-04T00:00:00.000Z')", ws); err != nil {
			return err
		}
		_, err := q.ExecContext(context.Background(), "INSERT INTO bots(id,project_id,name,kind,herdr_session,args_json,autostart,inject_hooks,hook_token,created_at) VALUES(?,'p-auto','auto-bot','claude','default','[]',1,0,'tok','2026-10-04T00:00:00.000Z')", botID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLiveStartupProbesLocalHerdrBeforeReconcileAndLateConnectAutostartsOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local herdr probe uses winenv on Windows (WP4/WP5); the fake login-shell probe does not apply")
	}
	t.Run("probes local herdr before startup reconcile", func(t *testing.T) {
		sockDir, err := os.MkdirTemp("", "am-hd-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sock := herdr.SessionSocket(sockDir, "am")
		methods := startFakeLocalHerdr(t, sock)

		var lock *countBotLock
		c := liveHostCore(t, "[server]\nherdr_session = \"am\"", func(c *core) {
			t.Setenv("HOME", sockDir)
			c.rt.HostExec = probeLiveExec{portstest.NewFakeHostExecPort(portstest.NewCallLog())}
			lock = &countBotLock{BotLock: c.rt.BotLock}
			c.rt.BotLock = lock
		})
		seedAutostartBot(t, c, "b-auto-boot")

		if c.hosts.sessions.LocalConnected() {
			t.Fatal("local herdr must start disconnected before startup probe")
		}
		if err := recoverStep(t, c, "reconcile local host").run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !c.hosts.sessions.LocalConnected() {
			t.Fatal("reconcile local host must probe local herdr first")
		}
		if err := recoverStep(t, c, "autostart local host").run(context.Background()); err != nil {
			t.Fatal(err)
		}
		c.state.Startup.SetReady(true)
		deadline := time.Now().Add(5 * time.Second)
		for c.run.reconcile.runner.AutostartStatus(hosts.LocalHost) != reconcile.AutostartDone && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := c.run.reconcile.runner.AutostartStatus(hosts.LocalHost); got != reconcile.AutostartDone {
			t.Fatalf("autostart status = %v, want done", got)
		}
		if n := lock.count("b-auto-boot"); n != 1 {
			t.Fatalf("boot autostart attempt count = %d, want 1", n)
		}
		if got := methods(); len(got) == 0 || got[0] != "ping" {
			t.Fatalf("expected ping before session.snapshot, got %v", got)
		}
		c.events.runtime.global.Established(context.Background(), hosts.LocalHost, "am", events.Role{Main: true}, false)
		if n := lock.count("b-auto-boot"); n != 1 {
			t.Fatalf("established after boot autostart must not re-run autostart: %d", n)
		}
	})

	t.Run("late local herdr triggers autostart once and only once", func(t *testing.T) {
		sockDir, err := os.MkdirTemp("", "am-hd-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

		var lock *countBotLock
		c := liveHostCore(t, "[server]\nherdr_session = \"am\"", func(c *core) {
			t.Setenv("HOME", sockDir)
			c.rt.HostExec = probeLiveExec{portstest.NewFakeHostExecPort(portstest.NewCallLog())}
			lock = &countBotLock{BotLock: c.rt.BotLock}
			c.rt.BotLock = lock
		})
		seedAutostartBot(t, c, "b-auto-late")

		if err := recoverStep(t, c, "reconcile local host").run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if c.hosts.sessions.LocalConnected() {
			t.Fatal("local herdr must remain disconnected when socket is absent")
		}
		if err := recoverStep(t, c, "autostart local host").run(context.Background()); err != nil {
			t.Fatal(err)
		}
		c.state.Startup.SetReady(true)
		time.Sleep(30 * time.Millisecond)
		if got := c.run.reconcile.runner.AutostartStatus(hosts.LocalHost); got != reconcile.AutostartNotRun {
			t.Fatalf("failed boot reconcile must leave autostart status not_run, got %v", got)
		}
		if n := lock.count("b-auto-late"); n != 0 {
			t.Fatalf("autostart must not run while disconnected: %d", n)
		}

		sock := herdr.SessionSocket(sockDir, "am")
		startFakeLocalHerdr(t, sock)
		c.events.runtime.global.SetConnected(context.Background(), events.Role{Main: true}, true)
		c.events.runtime.global.Established(context.Background(), hosts.LocalHost, "am", events.Role{Main: true}, false)

		if got := c.run.reconcile.runner.AutostartStatus(hosts.LocalHost); got != reconcile.AutostartDone {
			t.Fatalf("late local connect must run autostart, got %v", got)
		}
		if n := lock.count("b-auto-late"); n != 1 {
			t.Fatalf("late autostart attempt count = %d, want 1", n)
		}

		c.events.runtime.global.Established(context.Background(), hosts.LocalHost, "am", events.Role{Main: true}, true)
		if n := lock.count("b-auto-late"); n != 1 {
			t.Fatalf("reconnect must not re-run autostart, got %d", n)
		}
	})
}

func runHostGeneration(t *testing.T, c *core, runID string) *int64 {
	t.Helper()
	var run *db.Run
	if err := c.store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.Fetch[db.Run](context.Background(), q, runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return run.HostGeneration
}

func fencedEvents(t *testing.T, c *core) []map[string]any {
	t.Helper()
	backlog, _ := c.bus.Backlog(0)
	var out []map[string]any
	for _, ev := range backlog {
		if ev.Kind != "hook_fenced" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(ev.Data(), &payload); err != nil {
			t.Fatal(err)
		}
		out = append(out, payload)
	}
	return out
}

func TestLiveStartupRebasesActiveRemoteRunEpochsAndKeepsHostChangeGuard(t *testing.T) {
	t.Run("live", func(t *testing.T) {
		c := liveHostCore(t, "[[hosts]]\nname = \"gpu\"\nssh = \"u@gpu1\"\nherdr_session = \"am\"", nil)
		ctx := context.Background()
		err := c.store.Write(ctx, func(q db.CoreConn) error {
			for _, stmt := range []string{
				"INSERT INTO projects(id,path,label,host,created_at) VALUES('p-gpu','/remote','gpu','gpu','2026-10-04T00:00:00.000Z')",
				"INSERT INTO projects(id,path,label,host,created_at) VALUES('p-loc','/local','loc','local','2026-10-04T00:00:00.000Z')",
				"INSERT INTO bots(id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES('b-gpu','p-gpu','gpu-bot','claude','[]',0,1,'tok','2026-10-04T00:00:00.000Z')",
				"INSERT INTO bots(id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES('b-gpu2','p-gpu','gpu-bot2','claude','[]',0,1,'tok3','2026-10-04T00:00:00.000Z')",
				"INSERT INTO bots(id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES('b-loc','p-loc','loc-bot','claude','[]',0,1,'tok2','2026-10-04T00:00:00.000Z')",
				"INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at,host,host_generation) VALUES('r-active','b-gpu','running','working','%1','2026-10-04T10:00:00.000Z','gpu',111)",
				"INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at,host,host_generation) VALUES('r-ended','b-gpu','exited','idle','%2','2026-10-04T09:00:00.000Z','gpu',111)",
				"INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at,host,host_generation) VALUES('r-null','b-gpu2','starting','unknown','%3','2026-10-04T10:01:00.000Z','gpu',NULL)",
				"INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at,host,host_generation) VALUES('r-local','b-loc','running','working','%4','2026-10-04T10:00:00.000Z','local',222)",
			} {
				if _, err := q.ExecContext(ctx, stmt); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		if err := recoverStep(t, c, "hosts-apply-config").run(ctx); err != nil {
			t.Fatal(err)
		}

		wantEpoch := hosts.TargetEpoch(hosts.HostCfg{Name: "gpu", SSH: "u@gpu1", SSHPort: 22, HerdrSession: "am"})
		if got := runHostGeneration(t, c, "r-active"); got == nil || *got != wantEpoch {
			t.Fatalf("active remote run host_generation = %v, want %d", got, wantEpoch)
		}
		if got := runHostGeneration(t, c, "r-ended"); got == nil || *got != 111 {
			t.Fatalf("ended remote run must not rebase: %v", got)
		}
		if got := runHostGeneration(t, c, "r-null"); got != nil {
			t.Fatalf("null host_generation run must stay null: %v", *got)
		}
		if got := runHostGeneration(t, c, "r-local"); got == nil || *got != 222 {
			t.Fatalf("local run must not rebase: %v", *got)
		}

		runID := "r-active"
		if err := c.events.in.HookProcessor.ProcessFor(ctx, hookrecv.HookBody{
			BotID: "b-gpu", Provider: "claude", RunID: &runID,
			Payload: map[string]any{"hook_event_name": "PreToolUse", "session_id": "s1"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		if fenced := fencedEvents(t, c); len(fenced) != 0 {
			t.Fatalf("rebased active run must admit hook events, got fenced=%v", fenced)
		}

		c.hosts.conns.mgr.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu2", SSHPort: 22, HerdrSession: "am"}})
		if err := c.events.in.HookProcessor.ProcessFor(ctx, hookrecv.HookBody{
			BotID: "b-gpu", Provider: "claude", RunID: &runID,
			Payload: map[string]any{"hook_event_name": "PostToolUse", "session_id": "s1"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		fenced := fencedEvents(t, c)
		if len(fenced) != 1 || fenced[0]["why"] != "host_generation" {
			t.Fatalf("repointed host must still fence hook events, got %v", fenced)
		}
	})

	t.Run("shadow", func(t *testing.T) {
		c := shadowCore(t, nil)
		ctx := context.Background()
		err := c.store.Write(ctx, func(q db.CoreConn) error {
			if _, err := q.ExecContext(ctx, "INSERT INTO projects(id,path,label,host,created_at) VALUES('p-gpu','/remote','gpu','gpu','2026-10-04T00:00:00.000Z')"); err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, "INSERT INTO bots(id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES('b-gpu','p-gpu','gpu-bot','claude','[]',0,1,'tok','2026-10-04T00:00:00.000Z')"); err != nil {
				return err
			}
			_, err := q.ExecContext(ctx, "INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at,host,host_generation) VALUES('r-active','b-gpu','running','working','%1','2026-10-04T10:00:00.000Z','gpu',111)")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
			cfg.Hosts = []config.HostCfg{{Name: "gpu", SSH: "u@gpu1", SSHPort: 22, HerdrSession: "am"}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := recoverStep(t, c, "hosts-apply-config").run(ctx); err != nil {
			t.Fatal(err)
		}
		if got := runHostGeneration(t, c, "r-active"); got == nil || *got != 111 {
			t.Fatalf("shadow must not rebase active run host_generation: %v", got)
		}
	})
}

func installFakeSSH(t *testing.T, output string) string {
	t.Helper()
	binDir := t.TempDir()
	marker := filepath.Join(binDir, "ssh.calls")
	script := filepath.Join(binDir, "ssh")
	body := "#!/bin/sh\necho 1 >> " + marker + "\nprintf '%b\\n' '" + output + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	return marker
}

func TestLiveBuildSlotsSharesSSHProbedSnapshotterAndShadowStaysSealed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ssh on PATH is a POSIX shell script; Windows PATH handling differs")
	}
	t.Run("live", func(t *testing.T) {
		marker := installFakeSSH(t, `SLOTS\t3\t1`)
		remoteRoot := t.TempDir()
		cfg := "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"fake-builder\"\nremote_root = \"" + remoteRoot + "\"\n"
		c := liveHostCore(t, "", nil, func(opts *options) {
			cfgDir := t.TempDir()
			dataRef := "../" + filepath.Base(opts.dataDir)
			body := "[server]\nlisten='127.0.0.1:45678'\ndata_dir='" + dataRef + "'\n" + cfg
			if err := os.WriteFile(config.PathIn(cfgDir), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			opts.dataDir = cfgDir
		})
		if c.shadowRoot != "" {
			t.Fatalf("live mode must leave shadowRoot empty, got %q", c.shadowRoot)
		}
		shared := apibuildslots.Current()
		if shared == nil {
			t.Fatal("live mode must configure shared buildcounts snapshotter")
		}
		if shared.DataDir != c.dataRoot() || shared.DataDir == "" {
			t.Fatalf("shared snapshotter DataDir = %q, want %q", shared.DataDir, c.dataRoot())
		}
		if reflect.ValueOf(shared.Probe).Pointer() != reflect.ValueOf(buildcounts.SSHProbe).Pointer() {
			t.Fatal("live buildcounts snapshotter must use SSHProbe")
		}
		token, err := deps.Current().UIToken.Current()
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:45678/api/build-slots", nil)
		req.RemoteAddr = "127.0.0.1:43210"
		req.Header.Set("X-AM-Token", token)
		w := httptest.NewRecorder()
		c.liveHandler(fstest.MapFS{}).ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/build-slots = %d %s", w.Code, w.Body.String())
		}
		var v map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		row := v["remote"].(map[string]any)["hosts"].([]any)[0].(map[string]any)
		if row["active"] != float64(3) || row["waiting"] != float64(1) || v["total_active"] != float64(3) || v["total_waiting"] != float64(1) {
			t.Fatalf("expected SSH probe counts 3/1, got row=%v total=%v/%v", row, v["total_active"], v["total_waiting"])
		}
		calls, err := os.ReadFile(marker)
		if err != nil || strings.TrimSpace(string(calls)) == "" {
			t.Fatalf("expected fake ssh to be invoked, err=%v calls=%q", err, string(calls))
		}
	})

	t.Run("shadow", func(t *testing.T) {
		marker := installFakeSSH(t, `SLOTS\t3\t1`)
		c := shadowCore(t, nil)
		if apibuildslots.Current() != nil {
			t.Fatal("shadow mode must not configure shared live buildcounts snapshotter")
		}
		remoteRoot := t.TempDir()
		cfg := "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"fake-builder\"\nremote_root = \"" + remoteRoot + "\"\n"
		if err := os.WriteFile(config.PathIn(c.shadowRoot), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		const token = "shadow-build-token"
		deps.Configure(deps.Deps{DB: c.conn, DataDir: c.shadowRoot, UIToken: auth.Fixed(token), Upstream: http.NotFoundHandler()})
		t.Cleanup(deps.Reset)
		t.Setenv(deps.P2GroupsEnv, "build")
		req := httptest.NewRequest(http.MethodGet, "/api/build-slots", nil)
		req.Header.Set("X-AM-Token", token)
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("shadow GET /api/build-slots = %d %s", w.Code, w.Body.String())
		}
		var v map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		row := v["remote"].(map[string]any)["hosts"].([]any)[0].(map[string]any)
		if row["active"] != nil || row["waiting"] != nil {
			t.Fatalf("shadow must not run SSH probe, got row=%v", row)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("shadow mode must never invoke ssh")
		}
	})
}

func TestLiveRegistersConsoleBalanceLoopsAndShadowSkipsThem(t *testing.T) {
	t.Run("live", func(t *testing.T) {
		c := liveHostCore(t, "", nil)
		if !hasLoop(c, consolebalance.ClaudeLoopName) || !hasLoop(c, consolebalance.OpenAILoopName) {
			t.Fatalf("live mode must register both console balance loops")
		}
	})

	t.Run("shadow", func(t *testing.T) {
		c := shadowCore(t, nil)
		if hasLoop(c, consolebalance.ClaudeLoopName) || hasLoop(c, consolebalance.OpenAILoopName) {
			t.Fatalf("shadow mode must not register console balance loops")
		}
		if c.ai.console == nil {
			t.Fatal("console service must still be wired for API reads")
		}
	})
}
