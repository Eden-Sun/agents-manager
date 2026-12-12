package extaccess

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

var (
	loopback = netip.MustParseAddr("127.0.0.1")
	external = netip.MustParseAddr("127.0.0.2")
)

type rig struct {
	a        *Access
	store    *config.Store
	port     uint16
	preview  uint16
	restrict atomic.Int32
	stream   chan struct{}
}

func freeOnBoth(t *testing.T) uint16 {
	t.Helper()
	for range 50 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := uint16(l.Addr().(*net.TCPAddr).Port)
		o, err := net.Listen("tcp", netip.AddrPortFrom(external, port).String())
		_ = l.Close()
		if err == nil {
			_ = o.Close()
			return port
		}
	}
	t.Fatal("no port free on both loopback and 127.0.0.2")
	return 0
}

func newStore(t *testing.T, body string) *config.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if body != "" {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newRig(t *testing.T, ext string) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{port: freeOnBoth(t), preview: freeOnBoth(t), stream: make(chan struct{})}
	r.store = newStore(t, "[server]\nexternal_access = "+ext+"\n")
	var previewLoopback net.Listener
	t.Cleanup(func() {
		cancel()
		if previewLoopback != nil {
			_ = previewLoopback.Close()
		}
	})
	r.a = New(Deps{
		Config:      r.store,
		Port:        r.port,
		PreviewPort: func() uint16 { return r.preview },
		Interfaces:  func() ([]netip.Addr, error) { return []netip.Addr{external}, nil },
		Handler: func(port uint16) http.Handler {
			return r.a.Guard(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/stream" {
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, "first\n")
					http.NewResponseController(w).Flush()
					select {
					case <-r.a.Lease(req):
					case <-req.Context().Done():
					case <-r.stream:
					}
					return
				}
				_, _ = fmt.Fprintf(w, "%d", port)
			}))
		},
		PreviewLoopback: func(ctx context.Context, port uint16) bool {
			l, err := net.Listen("tcp", netip.AddrPortFrom(loopback, port).String())
			if err != nil {
				return false
			}
			previewLoopback = l
			return true
		},
		RestrictLocalPreviews: func(context.Context) { r.restrict.Add(1) },
		Shutdown:              ctx,
	}, ext == "true")
	return r
}

func (r *rig) ext() netip.AddrPort { return netip.AddrPortFrom(external, r.port) }

func (r *rig) extPreview() netip.AddrPort { return netip.AddrPortFrom(external, r.preview) }

func dials(addr netip.AddrPort) bool {
	c, err := net.DialTimeout("tcp", addr.String(), time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func locked[T any](t *testing.T, a *Access, f func() T) T {
	t.Helper()
	unlock, err := a.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	return f()
}

func get(t *testing.T, url, host string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if host != "" {
		req.Host = host
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestExternalAccessSwitchesRealSocketsAndDrainsOnlyExternalConnections(t *testing.T) {
	r := newRig(t, "false")
	ctx := context.Background()
	r.a.Start(ctx, false)
	if dials(r.ext()) || dials(r.extPreview()) {
		t.Fatal("nothing external is bound while disabled")
	}
	local := httpTestServer(t, r.a.d.Handler(r.port))
	if code, body := get(t, local+"/x", "device.tail123.ts.net"); code != http.StatusForbidden || !strings.Contains(body, `"external_access_disabled"`) {
		t.Fatalf("proxied request while disabled = %d %s", code, body)
	}
	if code, _ := get(t, local+"/x", ""); code != http.StatusOK {
		t.Fatalf("local request = %d", code)
	}
	if err := locked(t, r.a, func() error { return r.a.Enable(ctx) }); err != nil {
		t.Fatal(err)
	}
	s := locked(t, r.a, func() any { return r.a.Settings(ctx) })
	if fmt.Sprint(s) != fmt.Sprintf("{true true [http://%s]}", r.ext()) {
		t.Fatalf("settings = %v", s)
	}
	if code, body := get(t, "http://"+r.ext().String()+"/x", ""); code != http.StatusOK || body != fmt.Sprint(r.port) {
		t.Fatalf("external management = %d %s", code, body)
	}
	if code, body := get(t, "http://"+r.extPreview().String()+"/x", ""); code != http.StatusOK || body != fmt.Sprint(r.preview) {
		t.Fatalf("external preview = %d %s", code, body)
	}
	cfg, _ := r.store.Get()
	if cfg.Server.ExternalAccess == nil || !*cfg.Server.ExternalAccess {
		t.Fatal("enable persists external_access = true")
	}
	extConn := openStream(t, r.ext(), "")
	localConn := openStream(t, netip.MustParseAddrPort(strings.TrimPrefix(local, "http://")), "")
	if err := locked(t, r.a, func() error { return r.a.Disable(ctx) }); err != nil {
		t.Fatal(err)
	}
	if !closedSoon(extConn) {
		t.Fatal("the external stream must be cut when access is disabled")
	}
	if closedSoon(localConn) {
		t.Fatal("a local stream must survive")
	}
	close(r.stream)
	if dials(r.ext()) || dials(r.extPreview()) {
		t.Fatal("external listeners must be gone")
	}
	if r.restrict.Load() != 1 {
		t.Fatal("disable restricts local previews once")
	}
	cfg, _ = r.store.Get()
	if cfg.Server.ExternalAccess == nil || *cfg.Server.ExternalAccess {
		t.Fatal("disable persists false")
	}
	if code, _ := get(t, local+"/x", "device.tail123.ts.net"); code != http.StatusForbidden {
		t.Fatal("proxied requests are refused again")
	}
}

func httpTestServer(t *testing.T, h http.Handler) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + l.Addr().String()
}

func openStream(t *testing.T, addr netip.AddrPort, host string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr.String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if host == "" {
		host = addr.String()
	}
	_, _ = fmt.Fprintf(c, "GET /stream HTTP/1.1\r\nHost: %s\r\n\r\n", host)
	br := bufio.NewReader(c)
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("stream head: %v", err)
		}
		if strings.Contains(line, "first") {
			break
		}
	}
	return c
}

func closedSoon(c net.Conn) bool {
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 4096)
	for {
		_, err := c.Read(buf)
		if err == nil {
			continue
		}
		var ne net.Error
		return !(errors.As(err, &ne) && ne.Timeout())
	}
}

func TestExternalAccessRollsBackAllListenersWhenThePreviewPortIsTaken(t *testing.T) {
	r := newRig(t, "false")
	ctx := context.Background()
	busy, err := net.Listen("tcp", r.extPreview().String())
	if err != nil {
		t.Fatal(err)
	}
	r.a.Start(ctx, false)
	err = locked(t, r.a, func() error { return r.a.Enable(ctx) })
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf(":%d", r.preview)) {
		t.Fatalf("enable = %v", err)
	}
	s := locked(t, r.a, func() any { return r.a.Settings(ctx) })
	if fmt.Sprint(s) != "{false false []}" || r.a.AllowLAN() || dials(r.ext()) {
		t.Fatalf("rollback left state behind: %v", s)
	}
	cfg, _ := r.store.Get()
	if cfg.Server.ExternalAccess == nil || *cfg.Server.ExternalAccess {
		t.Fatal("a failed enable is not persisted")
	}
	_ = busy.Close()
	if err := locked(t, r.a, func() error { return r.a.Enable(ctx) }); err != nil {
		t.Fatal(err)
	}
	if err := locked(t, r.a, func() error { return r.a.Disable(ctx) }); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshRecoversFromFailedStartupInterfaceEnumeration(t *testing.T) {
	r := newRig(t, "true")
	r.a.replaceEpoch(nil)
	ctx := context.Background()
	r.a.startListeners(ctx, true, func() ([]netip.Addr, error) { return nil, errors.New("test interface enumeration failure") })
	if r.a.AllowLAN() || dials(r.ext()) {
		t.Fatal("startup failed")
	}
	r.a.refresh(ctx, func() ([]netip.Addr, error) { return []netip.Addr{external}, nil })
	if !r.a.AllowLAN() || !dials(r.ext()) {
		t.Fatal("refresh must retry the failed startup")
	}
	s := locked(t, r.a, func() any { return r.a.Settings(ctx) })
	if fmt.Sprint(s) != fmt.Sprintf("{true true [http://%s]}", r.ext()) {
		t.Fatalf("settings = %v", s)
	}
}

func TestManualDisableCancelsStartupInterfaceRecovery(t *testing.T) {
	r := newRig(t, "true")
	r.a.replaceEpoch(nil)
	ctx := context.Background()
	r.a.startListeners(ctx, true, func() ([]netip.Addr, error) { return nil, errors.New("test interface enumeration failure") })
	pending := locked(t, r.a, func() any { return r.a.Settings(ctx) })
	if fmt.Sprint(pending) != "{true false []}" {
		t.Fatalf("pending = %v", pending)
	}
	busy, err := net.Listen("tcp", r.extPreview().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := locked(t, r.a, func() error { return r.a.Enable(ctx) }); err == nil {
		t.Fatal("enable with the preview port taken must fail")
	}
	if got := locked(t, r.a, func() any { return r.a.Settings(ctx) }); fmt.Sprint(got) != fmt.Sprint(pending) {
		t.Fatalf("conflict changed the settings: %v", got)
	}
	_ = busy.Close()
	if err := locked(t, r.a, func() error { return r.a.Disable(ctx) }); err != nil {
		t.Fatal(err)
	}
	r.a.refresh(ctx, func() ([]netip.Addr, error) {
		t.Fatal("external refresh should no longer enumerate interfaces")
		return nil, nil
	})
	cfg, _ := r.store.Get()
	if r.a.AllowLAN() || cfg.Server.ExternalAccess == nil || *cfg.Server.ExternalAccess || dials(r.ext()) {
		t.Fatal("disabled stays disabled")
	}
}

func TestRefreshDoesNotEnableADaemonThatStartedWithExternalAccessOff(t *testing.T) {
	r := newRig(t, "false")
	ctx := context.Background()
	r.a.startListeners(ctx, false, func() ([]netip.Addr, error) {
		t.Fatal("disabled startup should not enumerate interfaces")
		return nil, nil
	})
	if err := r.store.Update(ctx, func(c *config.Config) error {
		on := true
		c.Server.ExternalAccess = &on
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.a.refresh(ctx, func() ([]netip.Addr, error) {
		t.Fatal("external refresh only retries an attempted startup")
		return nil, nil
	})
	if r.a.AllowLAN() {
		t.Fatal("refresh enabled it")
	}
}

func TestRefreshRebindsThePreviewListenerAfterTheStartupConflictClears(t *testing.T) {
	r := newRig(t, "true")
	r.a.replaceEpoch(nil)
	ctx := context.Background()
	busyLoop, err := net.Listen("tcp", netip.AddrPortFrom(loopback, r.preview).String())
	if err != nil {
		t.Fatal(err)
	}
	busyExt, err := net.Listen("tcp", r.extPreview().String())
	if err != nil {
		t.Fatal(err)
	}
	list := func() ([]netip.Addr, error) { return []netip.Addr{external}, nil }
	r.a.startListeners(ctx, true, list)
	if !r.a.AllowLAN() || r.a.ready.Load() {
		t.Fatal("management is up, preview loopback is not")
	}
	if _, ok := r.a.listeners[r.extPreview()]; ok {
		t.Fatal("no external preview without the loopback preview")
	}
	_ = busyLoop.Close()
	r.a.refresh(ctx, list)
	if !r.a.ready.Load() || !dials(netip.AddrPortFrom(loopback, r.preview)) {
		t.Fatal("refresh rebinds the loopback preview")
	}
	if _, ok := r.a.listeners[r.extPreview()]; ok {
		t.Fatal("external preview port is still taken")
	}
	_ = busyExt.Close()
	r.a.refresh(ctx, list)
	if _, ok := r.a.listeners[r.extPreview()]; !ok || !dials(r.extPreview()) {
		t.Fatal("refresh binds the external preview once it is free")
	}
}

func TestExistingInstallationKeepsDirectAndProxiedAccessAtStartup(t *testing.T) {
	r := newRig(t, "false")
	ctx := context.Background()
	if err := r.store.Update(ctx, func(c *config.Config) error {
		c.Server.ExternalAccess = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	persisted, err := InitializeConfig(ctx, r.store, true, false, "/usr/local/bin/agents-managerd")
	if err != nil || !persisted {
		t.Fatalf("persisted = %v %v", persisted, err)
	}
	r.a.replaceEpoch(newEpoch(context.Background()))
	r.a.Start(ctx, persisted)
	if code, _ := get(t, "http://"+r.ext().String()+"/x", ""); code != http.StatusOK {
		t.Fatalf("direct external = %d", code)
	}
	local := httpTestServer(t, r.a.d.Handler(r.port))
	if code, _ := get(t, local+"/x", "device.tail123.ts.net"); code != http.StatusOK {
		t.Fatalf("proxied = %d", code)
	}
	cfg, _ := r.store.Get()
	if cfg.Server.ExternalAccess == nil || !*cfg.Server.ExternalAccess {
		t.Fatal("persisted true")
	}
	if err := locked(t, r.a, func() error { return r.a.Disable(ctx) }); err != nil {
		t.Fatal(err)
	}
}
