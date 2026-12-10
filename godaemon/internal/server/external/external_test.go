package external

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type memConfig struct {
	mu      sync.Mutex
	cfg     config.Config
	saveErr error
}

func (m *memConfig) Get() (config.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.cfg
	if m.cfg.Server.ExternalAccess != nil {
		v := *m.cfg.Server.ExternalAccess
		out.Server.ExternalAccess = &v
	}
	return out, nil
}

func (m *memConfig) Update(_ context.Context, edit func(*config.Config) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	return edit(&m.cfg)
}

func (m *memConfig) set(v *bool) {
	m.mu.Lock()
	m.cfg.Server.ExternalAccess = v
	m.mu.Unlock()
}

func (m *memConfig) value() string {
	cfg, _ := m.Get()
	if cfg.Server.ExternalAccess == nil {
		return "unset"
	}
	return fmt.Sprint(*cfg.Server.ExternalAccess)
}

func boolp(v bool) *bool { return &v }

var externalIP = netip.MustParseAddr("127.0.0.2")

type rig struct {
	t          *testing.T
	ctx        context.Context
	cfg        *memConfig
	a          *Access
	port       uint16
	preview    uint16
	external   netip.AddrPort
	loopPrev   net.Listener
	restricted atomic.Int32
	spawnOK    atomic.Bool
	release    chan struct{}
}

func freePort(t *testing.T, ip netip.Addr) (net.Listener, uint16) {
	t.Helper()
	ln, err := net.Listen("tcp", netip.AddrPortFrom(ip, 0).String())
	if err != nil {
		t.Skipf("cannot bind %s here: %v", ip, err)
	}
	return ln, uint16(ln.Addr().(*net.TCPAddr).Port)
}

func portFreeOnBoth(t *testing.T) uint16 {
	t.Helper()
	for i := 0; i < 20; i++ {
		ln, port := freePort(t, netip.MustParseAddr("127.0.0.1"))
		other, err := net.Listen("tcp", netip.AddrPortFrom(externalIP, port).String())
		ln.Close()
		if err == nil {
			other.Close()
			return port
		}
	}
	t.Fatal("no port was free on both addresses")
	return 0
}

func newRig(t *testing.T, enabled bool) *rig {
	t.Helper()
	probe, _ := freePort(t, externalIP)
	probe.Close()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &rig{t: t, ctx: ctx, cfg: &memConfig{}, port: portFreeOnBoth(t), preview: portFreeOnBoth(t), release: make(chan struct{})}
	t.Cleanup(func() { close(r.release) })
	r.cfg.set(boolp(false))
	r.external = netip.AddrPortFrom(externalIP, r.port)
	r.spawnOK.Store(true)
	main := http.NewServeMux()
	main.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "main") })
	main.HandleFunc("/hold", func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-req.Context().Done():
		case <-r.release:
		}
	})
	a, err := New(Deps{
		Config: r.cfg, Port: r.port, Main: main,
		Preview: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "preview") }),
		SpawnPreviewLoopback: func(_ context.Context, port uint16) bool {
			if !r.spawnOK.Load() {
				return false
			}
			ln, err := net.Listen("tcp", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port).String())
			if err != nil {
				return false
			}
			r.loopPrev = ln
			t.Cleanup(func() { ln.Close() })
			return true
		},
		RestrictLocalPreviews: func(context.Context) { r.restricted.Add(1) },
		Interfaces:            func() ([]netip.Addr, error) { return []netip.Addr{externalIP}, nil },
		Shutdown:              ctx,
	}, enabled)
	if err != nil {
		t.Fatal(err)
	}
	r.a = a
	return r
}

func reachable(addr netip.AddrPort) bool {
	c, err := net.DialTimeout("tcp", addr.String(), time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func body(t *testing.T, addr netip.AddrPort) string {
	t.Helper()
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Get("http://" + addr.String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func (r *rig) locked(f func() error) error {
	unlock, err := r.a.Lock(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer unlock()
	return f()
}

func (r *rig) enable() error  { return r.locked(func() error { return r.a.Enable(r.ctx) }) }
func (r *rig) disable() error { return r.locked(func() error { return r.a.Disable(r.ctx) }) }

func (r *rig) settings() Settings {
	var s Settings
	_ = r.locked(func() error { s = r.a.Settings(r.ctx); return nil })
	return s
}

func (r *rig) bound(addr netip.AddrPort) bool {
	var ok bool
	_ = r.locked(func() error { _, ok = r.a.listeners[addr]; return nil })
	return ok
}

func never(t *testing.T, what string) func() ([]netip.Addr, error) {
	return func() ([]netip.Addr, error) {
		t.Errorf("%s", what)
		return nil, errors.New(what)
	}
}

func TestExternalAccessSwitchesRealSocketsAndDrainsOnlyExternalConnections(t *testing.T) {
	r := newRig(t, false)
	previewExt := netip.AddrPortFrom(externalIP, r.preview)
	previewLoop := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), r.preview)
	r.a.Start(r.ctx, false, r.preview)
	if reachable(r.external) || reachable(previewExt) {
		t.Fatal("a daemon started with external access off binds nothing outside loopback")
	}
	if !reachable(previewLoop) {
		t.Fatal("the loopback preview listener starts either way")
	}
	if s := r.settings(); s.Enabled || s.Available || len(s.URLs) != 0 {
		t.Fatalf("%+v", s)
	}
	local := httptest.NewServer(r.a.Lease(r.a.deps.Main))
	defer local.Close()

	if err := r.enable(); err != nil {
		t.Fatal(err)
	}
	s := r.settings()
	if !s.Enabled || !s.Available || len(s.URLs) != 1 || s.URLs[0] != "http://"+r.external.String() {
		t.Fatalf("%+v", s)
	}
	if r.cfg.value() != "true" || !r.a.AllowLAN() {
		t.Fatal("the setting is saved and the gate opens")
	}
	if body(t, r.external) != "main" || body(t, previewExt) != "preview" {
		t.Fatal("the management port serves the app and the preview port serves previews")
	}
	extHold, err := http.Get("http://" + r.external.String() + "/hold")
	if err != nil {
		t.Fatal(err)
	}
	defer extHold.Body.Close()
	idle, err := net.Dial("tcp", r.external.String())
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	req, _ := http.NewRequest(http.MethodGet, local.URL+"/hold", nil)
	req.Host = "agm-host.tailnet.ts.net:7788"
	proxied, err := http.DefaultClient.Do(req)
	if err != nil || proxied.StatusCode != http.StatusOK {
		t.Fatalf("a proxied request passes while access is on: %v", err)
	}
	defer proxied.Body.Close()

	if err := r.disable(); err != nil {
		t.Fatal(err)
	}
	for name, rd := range map[string]io.Reader{"external": extHold.Body, "proxied": proxied.Body, "idle": idle} {
		done := make(chan error, 1)
		go func() { _, err := io.ReadAll(rd); done <- err }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("the %s connection must be dropped when access is turned off", name)
		}
	}
	if reachable(r.external) || reachable(previewExt) || !reachable(previewLoop) {
		t.Fatal("only the external listeners close")
	}
	if s := r.settings(); s.Enabled || s.Available || len(s.URLs) != 0 || r.cfg.value() != "false" {
		t.Fatalf("%+v", s)
	}
	if r.restricted.Load() != 1 {
		t.Fatal("local previews are re-checked after access is turned off")
	}
	req, _ = http.NewRequest(http.MethodGet, local.URL+"/", nil)
	req.Host = "agm-host.tailnet.ts.net:7788"
	denied, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer denied.Body.Close()
	if b, _ := io.ReadAll(denied.Body); denied.StatusCode != http.StatusForbidden || string(b) != `{"error":"external_access_disabled"}` {
		t.Fatalf("an external request is refused once access is off: %d %s", denied.StatusCode, b)
	}
	ok, err := http.Get(local.URL + "/")
	if err != nil || ok.StatusCode != http.StatusOK {
		t.Fatalf("local requests keep working: %v", err)
	}
	ok.Body.Close()
	if err := r.disable(); err != nil || r.restricted.Load() != 1 {
		t.Fatal("turning off what is already off does nothing")
	}
}

func TestExternalAccessRollsBackAllListenersWhenThePreviewPortIsTaken(t *testing.T) {
	r := newRig(t, false)
	busy, err := net.Listen("tcp", netip.AddrPortFrom(externalIP, r.preview).String())
	if err != nil {
		t.Fatal(err)
	}
	r.a.Start(r.ctx, false, r.preview)
	err = r.enable()
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf(":%d", r.preview)) || !strings.HasPrefix(err.Error(), "bind ") {
		t.Fatalf("the failure names the address: %v", err)
	}
	if s := r.settings(); s.Enabled || s.Available || len(s.URLs) != 0 {
		t.Fatalf("%+v", s)
	}
	if r.a.AllowLAN() || r.cfg.value() != "false" || reachable(r.external) {
		t.Fatal("nothing is left bound or saved after a failed enable")
	}
	busy.Close()
	if err := r.enable(); err != nil {
		t.Fatalf("enabling works once the port frees: %v", err)
	}
	if err := r.disable(); err != nil {
		t.Fatal(err)
	}
}

func TestEnableRefusesWithoutInterfacesAPreviewListenerOrASavedSetting(t *testing.T) {
	r := newRig(t, false)
	if err := r.enable(); err == nil || err.Error() != msgPreviewUnset {
		t.Fatalf("before start: %v", err)
	}
	r.spawnOK.Store(false)
	r.a.Start(r.ctx, false, r.preview)
	if err := r.enable(); err == nil || err.Error() != fmt.Sprintf("preview listener is unavailable on port %d", r.preview) {
		t.Fatalf("no preview listener: %v", err)
	}
	r.spawnOK.Store(true)
	r.a.deps.Interfaces = func() ([]netip.Addr, error) { return nil, nil }
	if err := r.enable(); err == nil || err.Error() != msgNoInterfaces {
		t.Fatalf("no interfaces: %v", err)
	}
	r.a.deps.Interfaces = func() ([]netip.Addr, error) { return nil, errors.New("boom") }
	if err := r.enable(); err == nil || err.Error() != "list network interfaces: boom" {
		t.Fatalf("enumeration failure: %v", err)
	}
	r.a.deps.Interfaces = func() ([]netip.Addr, error) { return []netip.Addr{externalIP}, nil }
	r.cfg.saveErr = errors.New("disk full")
	if err := r.enable(); err == nil || err.Error() != "save external access setting: disk full" {
		t.Fatalf("save failure: %v", err)
	}
	if r.a.AllowLAN() || reachable(r.external) {
		t.Fatal("a setting that could not be saved leaves nothing bound")
	}
	r.cfg.saveErr = nil
	if err := r.enable(); err != nil {
		t.Fatal(err)
	}
	r.cfg.saveErr = errors.New("disk full")
	if err := r.disable(); err == nil || err.Error() != "save external access setting: disk full" || !r.a.AllowLAN() || !reachable(r.external) {
		t.Fatalf("a disable that could not be saved changes nothing: %v", err)
	}
}

func TestRefreshRecoversFromFailedStartupInterfaceEnumeration(t *testing.T) {
	r := newRig(t, false)
	r.cfg.set(boolp(true))
	r.a.startListeners(r.ctx, true, r.preview, func() ([]netip.Addr, error) { return nil, errors.New("test interface enumeration failure") })
	if r.a.AllowLAN() || reachable(r.external) {
		t.Fatal("a failed startup leaves access off")
	}
	r.a.refreshInterfaces(r.ctx, func() ([]netip.Addr, error) { return []netip.Addr{externalIP}, nil })
	if !r.a.AllowLAN() || !reachable(r.external) {
		t.Fatal("the next refresh recovers")
	}
	if s := r.settings(); !s.Enabled || !s.Available || len(s.URLs) != 1 || s.URLs[0] != "http://"+r.external.String() {
		t.Fatalf("%+v", s)
	}
}

func TestManualDisableCancelsStartupInterfaceRecovery(t *testing.T) {
	r := newRig(t, false)
	r.cfg.set(boolp(true))
	r.a.startListeners(r.ctx, true, r.preview, func() ([]netip.Addr, error) { return nil, errors.New("test interface enumeration failure") })
	pending := r.settings()
	if !pending.Enabled || pending.Available || len(pending.URLs) != 0 {
		t.Fatalf("%+v", pending)
	}
	busy, err := net.Listen("tcp", netip.AddrPortFrom(externalIP, r.preview).String())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.enable(); err == nil {
		t.Fatal("the preview port is taken")
	}
	if s := r.settings(); s.Enabled != pending.Enabled || s.Available != pending.Available || len(s.URLs) != 0 {
		t.Fatalf("a failed enable keeps the pending state: %+v", s)
	}
	busy.Close()
	if err := r.disable(); err != nil {
		t.Fatal(err)
	}
	r.a.refreshInterfaces(r.ctx, never(t, "external refresh should no longer enumerate interfaces"))
	if r.a.AllowLAN() || r.cfg.value() != "false" || reachable(r.external) {
		t.Fatal("a manual disable ends the startup retry")
	}
}

func TestRefreshDoesNotEnableADaemonThatStartedWithExternalAccessOff(t *testing.T) {
	r := newRig(t, false)
	r.a.startListeners(r.ctx, false, r.preview, never(t, "disabled startup should not enumerate interfaces"))
	r.cfg.set(boolp(true))
	r.a.refreshInterfaces(r.ctx, never(t, "external refresh only retries an attempted startup"))
	if r.a.AllowLAN() {
		t.Fatal("a config edit alone does not open the gate")
	}
}

func TestRefreshRebindsThePreviewListenerAfterTheStartupConflictClears(t *testing.T) {
	r := newRig(t, false)
	r.cfg.set(boolp(true))
	loop := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), r.preview)
	ext := netip.AddrPortFrom(externalIP, r.preview)
	busyLoop, err := net.Listen("tcp", loop.String())
	if err != nil {
		t.Fatal(err)
	}
	busyExt, err := net.Listen("tcp", ext.String())
	if err != nil {
		t.Fatal(err)
	}
	list := func() ([]netip.Addr, error) { return []netip.Addr{externalIP}, nil }
	r.a.startListeners(r.ctx, true, r.preview, list)
	if !r.a.AllowLAN() || r.bound(ext) || !r.bound(r.external) {
		t.Fatal("startup binds what it can and stays on")
	}
	busyLoop.Close()
	r.a.refreshInterfaces(r.ctx, list)
	if !r.a.previewReady.Load() || !reachable(loop) || r.bound(ext) {
		t.Fatal("the loopback preview listener comes back first")
	}
	busyExt.Close()
	r.a.refreshInterfaces(r.ctx, list)
	if !r.bound(ext) || body(t, ext) != "preview" || !reachable(loop) {
		t.Fatal("then the external preview listener")
	}
}

func TestRefreshDropsListenersWhoseInterfaceWentAwayAndRebindsDeadOnes(t *testing.T) {
	r := newRig(t, false)
	r.a.Start(r.ctx, false, r.preview)
	if err := r.enable(); err != nil {
		t.Fatal(err)
	}
	r.a.refreshInterfaces(r.ctx, func() ([]netip.Addr, error) { return nil, errors.New("flaky") })
	if !reachable(r.external) {
		t.Fatal("an unreadable interface list changes nothing")
	}
	r.a.refreshInterfaces(r.ctx, func() ([]netip.Addr, error) { return nil, nil })
	if r.bound(r.external) || !r.a.AllowLAN() {
		t.Fatal("a vanished interface loses its listeners but access stays on")
	}
	list := func() ([]netip.Addr, error) { return []netip.Addr{externalIP}, nil }
	deadline := time.Now().Add(5 * time.Second)
	for !r.bound(r.external) || !reachable(r.external) {
		if time.Now().After(deadline) {
			t.Fatal("the listener is rebound when the interface returns")
		}
		r.a.refreshInterfaces(r.ctx, list)
		time.Sleep(20 * time.Millisecond)
	}
	if s := r.settings(); len(s.URLs) != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestShutdownClosesEveryExternalListener(t *testing.T) {
	r := newRig(t, false)
	ctx, cancel := context.WithCancel(r.ctx)
	r.a.deps.Shutdown = ctx
	r.a.Start(r.ctx, false, r.preview)
	if err := r.enable(); err != nil {
		t.Fatal(err)
	}
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for reachable(r.external) {
		if time.Now().After(deadline) {
			t.Fatal("listeners must close with the daemon")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExternalAccessMigrationDistinguishesOldInstallationsFromFirstLaunch(t *testing.T) {
	direct, bundle := "/usr/local/bin/agents-managerd", "/Applications/AG Man.app/Contents/MacOS/agents-managerd"
	for _, c := range []struct {
		existing, windows bool
		exe               string
		want              bool
	}{
		{false, false, direct, false},
		{false, false, bundle, false},
		{false, true, direct, false},
		{true, false, direct, true},
		{true, false, bundle, false},
		{true, true, direct, false},
	} {
		store := &memConfig{}
		got, err := InitializeConfig(context.Background(), store, c.existing, c.windows, c.exe)
		if err != nil || got != c.want {
			t.Errorf("%+v: %v %v", c, got, err)
		}
		again, err := InitializeConfig(context.Background(), store, true, !c.windows, direct)
		if err != nil || again != c.want || store.value() != fmt.Sprint(c.want) {
			t.Errorf("%+v: the first decision is kept: %v %s", c, again, store.value())
		}
	}
	for exe, want := range map[string]bool{
		bundle: true, direct: false, "/X.app/Contents/MacOS/bin": true, "/X.app/Contents/Resources/bin": false,
		"/X.app/Other/MacOS/bin": false, "/X/Contents/MacOS/bin": false, "/.app/Contents/MacOS/bin": false, "bin": false,
	} {
		if InAppBundle(exe) != want {
			t.Errorf("InAppBundle(%s) != %v", exe, want)
		}
	}
	if got := ManagementAddress(netip.MustParseAddrPort("0.0.0.0:7788")); got.String() != "127.0.0.1:7788" {
		t.Fatal(got)
	}
}

func TestAnExistingInstallationKeepsDirectAccessAtStartup(t *testing.T) {
	r := newRig(t, false)
	r.cfg.set(nil)
	persisted, err := InitializeConfig(r.ctx, r.cfg, true, false, "/usr/local/bin/agents-managerd")
	if err != nil || !persisted {
		t.Fatalf("%v %v", persisted, err)
	}
	a, err := New(r.a.deps, persisted)
	if err != nil {
		t.Fatal(err)
	}
	r.a = a
	a.Start(r.ctx, persisted, r.preview)
	if !a.AllowLAN() || body(t, r.external) != "main" || r.cfg.value() != "true" {
		t.Fatal("an upgraded installation keeps answering on its external address")
	}
	if s := r.settings(); !s.Enabled || !s.Available || len(s.URLs) != 1 {
		t.Fatalf("%+v", s)
	}
	if err := r.disable(); err != nil || reachable(r.external) {
		t.Fatal(err)
	}
}

func TestOnlyRoutableInterfaceAddressesAreOffered(t *testing.T) {
	for raw, want := range map[string]bool{
		"192.168.1.5": true, "100.64.0.9": true, "169.254.1.1": true, "2001:db8::1": true, "fd00::1": true,
		"127.0.0.1": false, "::1": false, "0.0.0.0": false, "::": false, "224.0.0.1": false, "ff02::1": false,
		"fe80::1": false, "::ffff:192.168.1.5": false,
	} {
		if usable(netip.MustParseAddr(raw)) != want {
			t.Errorf("usable(%s) != %v", raw, want)
		}
	}
	got := sortedSet([]netip.Addr{netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("10.0.0.2"), netip.MustParseAddr("10.0.0.2"), netip.MustParseAddr("10.0.0.1")})
	if len(got) != 3 || got[0].String() != "10.0.0.1" || got[2].String() != "2001:db8::1" {
		t.Fatalf("%v", got)
	}
	if _, err := Addresses(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalAccessMatchesTheRustModuleVerbatim(t *testing.T) {
	b, err := os.ReadFile("../../../../daemon/src/external_access.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Join(strings.Fields(string(b)), " ")
	for _, s := range []string{
		`"` + msgNoInterfaces + `"`,
		`"` + msgListIfaces + `"`,
		`"` + msgSaveSetting + `"`,
		`"` + msgPreviewUnset + `"`,
		`"preview listener is unavailable on port {}"`,
		`format!("bind {addr}")`,
		`format!("http://{addr}")`,
		`Json(json!({"error":"external_access_disabled"}))`,
		`Duration::from_secs(5), Duration::from_secs(5),`,
		`Duration::from_millis(100)`,
		`Duration::from_millis(10)`,
		`is_some_and(|name| name == "MacOS")`,
		`is_some_and(|name| name == "Contents")`,
		`is_some_and(|ext| ext == "app")`,
		`.get_or_insert(existing && !windows && !in_app_bundle(exe))`,
	} {
		if !strings.Contains(src, s) {
			t.Errorf("external_access.rs drifted: %s", s)
		}
	}
	if RefreshEvery != 5*time.Second || bindRetryFor != 100*time.Millisecond || bindRetryEvery != 10*time.Millisecond {
		t.Error("timing drifted")
	}
}
