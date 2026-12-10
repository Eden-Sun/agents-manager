package external

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const (
	RefreshEvery     = 5 * time.Second
	bindRetryFor     = 100 * time.Millisecond
	bindRetryEvery   = 10 * time.Millisecond
	msgNoInterfaces  = "no active external network interfaces"
	msgListIfaces    = "list network interfaces"
	msgSaveSetting   = "save external access setting"
	msgPreviewUnset  = "preview listener has not started"
	msgPreviewNoPort = "preview listener is unavailable on port %d"
)

var ErrNotReady = errors.New("external: dependencies are not wired")

type Config interface {
	Get() (config.Config, error)
	Update(ctx context.Context, edit func(*config.Config) error) error
}

type Deps struct {
	Config                Config
	Port                  uint16
	Main                  http.Handler
	Preview               http.Handler
	SpawnPreviewLoopback  func(ctx context.Context, port uint16) bool
	RestrictLocalPreviews func(ctx context.Context)
	Interfaces            func() ([]netip.Addr, error)
	Shutdown              context.Context
}

type Settings struct {
	Enabled   bool
	Available bool
	URLs      []string
}

type epoch struct {
	ctx    context.Context
	cancel context.CancelFunc
}

type bound struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (b *bound) finished() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

type socket struct {
	addr netip.AddrPort
	ln   net.Listener
}

type Access struct {
	deps Deps

	epochMu sync.RWMutex
	epoch   *epoch

	lock      chan struct{}
	listeners map[netip.AddrPort]*bound

	previewOnce  sync.Once
	previewSet   atomic.Bool
	previewPort  uint16
	previewReady atomic.Bool
	retryStart   atomic.Bool
}

func New(deps Deps, enabled bool) (*Access, error) {
	if deps.Config == nil || deps.Main == nil || deps.Preview == nil || deps.SpawnPreviewLoopback == nil || deps.RestrictLocalPreviews == nil || deps.Shutdown == nil {
		return nil, ErrNotReady
	}
	if deps.Interfaces == nil {
		deps.Interfaces = Addresses
	}
	a := &Access{deps: deps, lock: make(chan struct{}, 1), listeners: map[netip.AddrPort]*bound{}}
	if enabled {
		a.epoch = a.newEpoch()
	}
	return a, nil
}

func (a *Access) newEpoch() *epoch {
	ctx, cancel := context.WithCancel(a.deps.Shutdown)
	return &epoch{ctx: ctx, cancel: cancel}
}

func (a *Access) Enabled() bool {
	a.epochMu.RLock()
	defer a.epochMu.RUnlock()
	return a.epoch != nil
}

func (a *Access) AllowLAN() bool { return a.Enabled() }

func (a *Access) State() access.State {
	if a.Enabled() {
		return access.Enabled
	}
	return access.Disabled
}

func (a *Access) Epoch() (context.Context, bool) {
	a.epochMu.RLock()
	defer a.epochMu.RUnlock()
	if a.epoch == nil {
		return nil, false
	}
	return a.epoch.ctx, true
}

func (a *Access) replaceEpoch(next *epoch) {
	a.retryStart.Store(false)
	a.epochMu.Lock()
	previous := a.epoch
	a.epoch = next
	a.epochMu.Unlock()
	if previous != nil {
		previous.cancel()
	}
}

func (a *Access) Lock(ctx context.Context) (func(), error) {
	select {
	case a.lock <- struct{}{}:
		return func() { <-a.lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func InitializeConfig(ctx context.Context, store Config, existing, windows bool, exe string) (bool, error) {
	cfg, err := store.Get()
	if err != nil {
		return false, err
	}
	if cfg.Server.ExternalAccess != nil {
		return *cfg.Server.ExternalAccess, nil
	}
	var out bool
	err = store.Update(ctx, func(cfg *config.Config) error {
		if cfg.Server.ExternalAccess == nil {
			v := existing && !windows && !InAppBundle(exe)
			cfg.Server.ExternalAccess = &v
		}
		out = *cfg.Server.ExternalAccess
		return nil
	})
	return out, err
}

func InAppBundle(exe string) bool {
	macos := filepath.Dir(exe)
	contents := filepath.Dir(macos)
	app := filepath.Dir(contents)
	return exe != macos && filepath.Base(macos) == "MacOS" && filepath.Base(contents) == "Contents" && filepath.Ext(app) == ".app" && filepath.Base(app) != ".app"
}

func ManagementAddress(configured netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), configured.Port())
}

func usable(ip netip.Addr) bool {
	if !ip.IsValid() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	return !ip.Is6() || !(ip.IsLinkLocalUnicast() || ip.Is4In6())
}

func Addresses() ([]netip.Addr, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagRunning == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			return nil, err
		}
		for _, raw := range addrs {
			ipnet, ok := raw.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipnet.IP)
			if !ok {
				continue
			}
			if ipnet.IP.To4() != nil {
				ip = ip.Unmap()
			}
			if usable(ip) {
				out = append(out, ip.WithZone(""))
			}
		}
	}
	return sortedSet(out), nil
}

func sortedSet(ips []netip.Addr) []netip.Addr {
	out := slices.Clone(ips)
	slices.SortFunc(out, netip.Addr.Compare)
	return slices.Compact(out)
}

func compareAddrPort(x, y netip.AddrPort) int {
	if c := x.Addr().Compare(y.Addr()); c != 0 {
		return c
	}
	return int(x.Port()) - int(y.Port())
}

func (a *Access) managementURLs() []string {
	var addrs []netip.AddrPort
	for addr := range a.listeners {
		if addr.Port() == a.deps.Port {
			addrs = append(addrs, addr)
		}
	}
	slices.SortFunc(addrs, compareAddrPort)
	urls := make([]string, len(addrs))
	for i, addr := range addrs {
		urls[i] = "http://" + addr.String()
	}
	return urls
}

func (a *Access) configuredOn() bool {
	cfg, err := a.deps.Config.Get()
	return err == nil && cfg.Server.ExternalAccess != nil && *cfg.Server.ExternalAccess
}

func (a *Access) Settings(context.Context) Settings {
	return Settings{Enabled: a.configuredOn(), Available: a.AllowLAN(), URLs: a.managementURLs()}
}

func (a *Access) ensurePreviewLoopback(ctx context.Context) error {
	if !a.previewSet.Load() {
		return errors.New(msgPreviewUnset)
	}
	if !a.previewReady.Load() {
		ready := a.deps.SpawnPreviewLoopback(ctx, a.previewPort)
		a.previewReady.Store(ready)
		if !ready {
			return fmt.Errorf(msgPreviewNoPort, a.previewPort)
		}
	}
	return nil
}

func (a *Access) Enable(ctx context.Context) error {
	ips, err := a.deps.Interfaces()
	if err != nil {
		err = fmt.Errorf("%s: %w", msgListIfaces, err)
	}
	return a.enable(ctx, ips, err, true)
}

func (a *Access) enable(ctx context.Context, ips []netip.Addr, listErr error, persist bool) error {
	if listErr != nil {
		return listErr
	}
	ips = sortedSet(ips)
	if persist {
		if len(ips) == 0 {
			return errors.New(msgNoInterfaces)
		}
		if err := a.ensurePreviewLoopback(ctx); err != nil {
			return err
		}
	}
	next := a.newEpoch()
	sockets, err := a.bindExternal(ctx, ips, persist)
	if err == nil && persist {
		if err = a.deps.Config.Update(ctx, func(cfg *config.Config) error {
			on := true
			cfg.Server.ExternalAccess = &on
			return nil
		}); err != nil {
			err = fmt.Errorf("%s: %w", msgSaveSetting, err)
		}
	}
	if err != nil {
		next.cancel()
		for _, s := range sockets {
			_ = s.ln.Close()
		}
		return err
	}
	a.replaceEpoch(next)
	a.activate(sockets, next)
	return nil
}

func (a *Access) Disable(ctx context.Context) error {
	if !a.AllowLAN() && !a.configuredOn() {
		a.retryStart.Store(false)
		return nil
	}
	if err := a.deps.Config.Update(ctx, func(cfg *config.Config) error {
		off := false
		cfg.Server.ExternalAccess = &off
		return nil
	}); err != nil {
		return fmt.Errorf("%s: %w", msgSaveSetting, err)
	}
	a.replaceEpoch(nil)
	stopped := a.listeners
	a.listeners = map[netip.AddrPort]*bound{}
	for _, b := range stopped {
		b.cancel()
	}
	previews := make(chan struct{})
	go func() {
		defer close(previews)
		defer func() {
			if p := recover(); p != nil {
				slog.Warn("could not check previews after external access was disabled", "error", p)
			}
		}()
		a.deps.RestrictLocalPreviews(context.WithoutCancel(ctx))
	}()
	for _, b := range stopped {
		<-b.done
	}
	<-previews
	return nil
}

func (a *Access) targets(ips []netip.Addr) []netip.AddrPort {
	var out []netip.AddrPort
	preview := a.previewSet.Load() && a.previewReady.Load()
	for _, ip := range ips {
		out = append(out, netip.AddrPortFrom(ip, a.deps.Port))
		if preview {
			out = append(out, netip.AddrPortFrom(ip, a.previewPort))
		}
	}
	slices.SortFunc(out, compareAddrPort)
	return slices.Compact(out)
}

func (a *Access) bindExternal(ctx context.Context, ips []netip.Addr, strict bool) ([]socket, error) {
	var sockets []socket
	for _, addr := range a.targets(ips) {
		if _, live := a.listeners[addr]; live {
			continue
		}
		ln, err := bindListener(ctx, addr, strict)
		if err != nil {
			err = fmt.Errorf("bind %s: %w", addr, err)
			if strict {
				return sockets, err
			}
			slog.Warn("external listener unavailable", "addr", addr.String(), "error", err)
			continue
		}
		sockets = append(sockets, socket{addr: addr, ln: ln})
	}
	return sockets, nil
}

func bindListener(ctx context.Context, addr netip.AddrPort, strict bool) (net.Listener, error) {
	retryUntil := time.Now().Add(bindRetryFor)
	for {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr.String())
		if err == nil || !(runtime.GOOS == "darwin" && strict && errors.Is(err, syscall.EADDRINUSE) && time.Now().Before(retryUntil)) {
			return ln, err
		}
		t := time.NewTimer(bindRetryEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

func (a *Access) activate(sockets []socket, e *epoch) {
	for _, s := range sockets {
		handler := a.deps.Preview
		if s.addr.Port() == a.deps.Port {
			handler = a.deps.Main
		}
		ctx, cancel := context.WithCancel(e.ctx)
		b := &bound{cancel: cancel, done: make(chan struct{})}
		go serve(ctx, s.ln, handler, b.done)
		a.listeners[s.addr] = b
		slog.Info("external listener bound", "addr", s.addr.String())
	}
}

func serve(ctx context.Context, ln net.Listener, handler http.Handler, done chan struct{}) {
	defer close(done)
	srv := &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return ctx }}
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = srv.Close()
		case <-stopped:
		}
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Warn("external listener stopped", "error", err)
	}
	close(stopped)
	_ = srv.Close()
}

func (a *Access) Start(ctx context.Context, enabled bool, previewPort uint16) {
	a.startListeners(ctx, enabled, previewPort, a.deps.Interfaces)
}

func (a *Access) startListeners(ctx context.Context, enabled bool, previewPort uint16, list func() ([]netip.Addr, error)) {
	a.previewOnce.Do(func() {
		a.previewPort = previewPort
		a.previewSet.Store(true)
	})
	_ = a.ensurePreviewLoopback(ctx)
	if !enabled {
		return
	}
	unlock, err := a.Lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	ips, err := list()
	if err != nil {
		err = fmt.Errorf("%s: %w", msgListIfaces, err)
	}
	if err := a.enable(ctx, ips, err, false); err != nil {
		a.retryStart.Store(true)
		slog.Error("external access could not start", "error", err)
	}
}

func (a *Access) RefreshLoop(ctx context.Context) {
	t := time.NewTicker(RefreshEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.refreshInterfaces(ctx, a.deps.Interfaces)
		}
	}
}

func (a *Access) refreshInterfaces(ctx context.Context, list func() ([]netip.Addr, error)) {
	unlock, err := a.Lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	_ = a.ensurePreviewLoopback(ctx)
	a.epochMu.RLock()
	current := a.epoch
	a.epochMu.RUnlock()
	if current == nil {
		if !a.retryStart.Load() {
			return
		}
		if !a.configuredOn() {
			a.retryStart.Store(false)
			return
		}
	}
	ips, err := list()
	if err != nil {
		return
	}
	if current == nil {
		_ = a.enable(ctx, ips, nil, false)
		return
	}
	ips = sortedSet(ips)
	targets := a.targets(ips)
	for addr, b := range a.listeners {
		if slices.Contains(targets, addr) && !b.finished() {
			continue
		}
		b.cancel()
		delete(a.listeners, addr)
	}
	if sockets, err := a.bindExternal(ctx, ips, false); err == nil {
		a.activate(sockets, current)
	}
}

func (a *Access) Lease(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !access.IsExternal(r) {
			next.ServeHTTP(w, r)
			return
		}
		lease, ok := a.Epoch()
		if !ok || lease.Err() != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"external_access_disabled"}`))
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		rc := http.NewResponseController(w)
		stop := context.AfterFunc(lease, func() {
			cancel()
			_ = rc.SetReadDeadline(time.Now())
			_ = rc.SetWriteDeadline(time.Now())
		})
		defer stop()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
