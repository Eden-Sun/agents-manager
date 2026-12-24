package extaccess

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
)

const RefreshEvery = 5 * time.Second

type Deps struct {
	Config                *config.Store
	Port                  uint16
	PreviewPort           func() uint16
	Interfaces            func() ([]netip.Addr, error)
	Listen                func(ctx context.Context, addr netip.AddrPort, strict bool) (net.Listener, error)
	Handler               func(port uint16) http.Handler
	PreviewLoopback       func(ctx context.Context, port uint16) bool
	RestrictLocalPreviews func(ctx context.Context)
	Shutdown              context.Context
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

type Access struct {
	d          Deps
	lock       chan struct{}
	epochMu    sync.RWMutex
	epoch      *epoch
	listeners  map[netip.AddrPort]*bound
	failed     map[netip.AddrPort]string
	previewMu  sync.Mutex
	previewSet bool
	preview    uint16
	ready      atomic.Bool
	retryStart atomic.Bool
}

var _ cclass.ExternalAccess = (*Access)(nil)

func New(d Deps, enabled bool) *Access {
	if d.Shutdown == nil {
		d.Shutdown = context.Background()
	}
	if d.Interfaces == nil {
		d.Interfaces = Addresses
	}
	if d.Listen == nil {
		d.Listen = BindListener
	}
	a := &Access{d: d, lock: make(chan struct{}, 1), listeners: map[netip.AddrPort]*bound{}, failed: map[netip.AddrPort]string{}}
	if enabled {
		a.epoch = newEpoch(context.Background())
	}
	return a
}

func newEpoch(parent context.Context) *epoch {
	ctx, cancel := context.WithCancel(parent)
	return &epoch{ctx: ctx, cancel: cancel}
}

func (a *Access) Enabled() bool {
	return a.currentEpoch() != nil
}

func (a *Access) AllowLAN() bool { return a.Enabled() }

func (a *Access) currentEpoch() *epoch {
	a.epochMu.RLock()
	defer a.epochMu.RUnlock()
	return a.epoch
}

func (a *Access) replaceEpoch(next *epoch) {
	a.retryStart.Store(false)
	a.epochMu.Lock()
	prev := a.epoch
	a.epoch = next
	a.epochMu.Unlock()
	if prev != nil {
		prev.cancel()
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

func (a *Access) configured() *bool {
	cfg, err := a.d.Config.Get()
	if err != nil {
		return nil
	}
	return cfg.Server.ExternalAccess
}

func (a *Access) configuredOn() bool {
	v := a.configured()
	return v != nil && *v
}

func (a *Access) Settings(context.Context) cclass.ExternalSettings {
	urls := []string{}
	for _, addr := range sortedAddrs(a.listeners) {
		if addr.Port() == a.d.Port {
			urls = append(urls, "http://"+addr.String())
		}
	}
	return cclass.ExternalSettings{Enabled: a.configuredOn(), Available: a.AllowLAN(), URLs: urls}
}

func sortedAddrs[V any](m map[netip.AddrPort]V) []netip.AddrPort {
	keys := slices.Collect(maps.Keys(m))
	slices.SortFunc(keys, netip.AddrPort.Compare)
	return keys
}

func (a *Access) Enable(ctx context.Context) error {
	ips, err := a.d.Interfaces()
	return a.enable(ctx, ips, err, true)
}

func (a *Access) setConfigured(ctx context.Context, on bool) error {
	if err := a.d.Config.Update(ctx, func(cfg *config.Config) error {
		cfg.Server.ExternalAccess = &on
		return nil
	}); err != nil {
		return fmt.Errorf("save external access setting: %w", err)
	}
	return nil
}

func (a *Access) enable(ctx context.Context, ips []netip.Addr, listErr error, persist bool) error {
	if listErr != nil {
		return fmt.Errorf("list network interfaces: %w", listErr)
	}
	if persist {
		if len(ips) == 0 {
			return errors.New("no active external network interfaces")
		}
		if err := a.ensurePreviewLoopback(ctx); err != nil {
			return err
		}
	}
	ep := newEpoch(a.d.Shutdown)
	sockets, err := a.bindExternal(ctx, ips, persist)
	if err != nil {
		ep.cancel()
		return err
	}
	if persist {
		if err := a.setConfigured(ctx, true); err != nil {
			closeSockets(sockets)
			ep.cancel()
			return err
		}
	}
	a.replaceEpoch(ep)
	a.activate(sockets, ep)
	return nil
}

func (a *Access) previewPort() (uint16, bool) {
	a.previewMu.Lock()
	defer a.previewMu.Unlock()
	return a.preview, a.previewSet
}

func (a *Access) ensurePreviewLoopback(ctx context.Context) error {
	port, ok := a.previewPort()
	if !ok {
		return errors.New("preview listener has not started")
	}
	if !a.ready.Load() {
		ready := a.d.PreviewLoopback != nil && a.d.PreviewLoopback(ctx, port)
		a.ready.Store(ready)
		if !ready {
			return fmt.Errorf("preview listener is unavailable on port %d", port)
		}
	}
	return nil
}

func (a *Access) Disable(ctx context.Context) error {
	if !a.AllowLAN() && !a.configuredOn() {
		a.retryStart.Store(false)
		return nil
	}
	if err := a.setConfigured(ctx, false); err != nil {
		return err
	}
	a.replaceEpoch(nil)
	stopped := a.listeners
	a.listeners = map[netip.AddrPort]*bound{}
	clear(a.failed)
	for _, b := range stopped {
		b.cancel()
	}
	previews := make(chan struct{})
	go func() {
		defer gosafe.Recover("extaccess.Access.Disable")
		defer close(previews)
		if a.d.RestrictLocalPreviews != nil {
			a.d.RestrictLocalPreviews(context.WithoutCancel(ctx))
		}
	}()
	for _, b := range stopped {
		<-b.done
	}
	<-previews
	return nil
}

func (a *Access) targets(ips []netip.Addr) map[netip.AddrPort]struct{} {
	ports := []uint16{a.d.Port}
	if port, ok := a.previewPort(); ok && a.ready.Load() {
		ports = append(ports, port)
	}
	out := map[netip.AddrPort]struct{}{}
	for _, ip := range ips {
		for _, port := range ports {
			out[netip.AddrPortFrom(ip, port)] = struct{}{}
		}
	}
	return out
}

type socket struct {
	addr netip.AddrPort
	l    net.Listener
}

func closeSockets(sockets []socket) {
	for _, s := range sockets {
		_ = s.l.Close()
	}
}

func (a *Access) bindExternal(ctx context.Context, ips []netip.Addr, strict bool) ([]socket, error) {
	var sockets []socket
	targets := a.targets(ips)
	for _, addr := range sortedAddrs(a.failed) {
		if _, wanted := targets[addr]; !wanted {
			delete(a.failed, addr)
			slog.Info("external listener no longer wanted", "addr", addr.String())
		}
	}
	for _, addr := range sortedAddrs(targets) {
		if _, live := a.listeners[addr]; live {
			continue
		}
		l, err := a.d.Listen(ctx, addr, strict)
		if err != nil {
			err = fmt.Errorf("bind %s: %w", addr, err)
			if strict {
				closeSockets(sockets)
				return nil, err
			}
			if a.failed[addr] != err.Error() {
				a.failed[addr] = err.Error()
				slog.Warn("external listener unavailable", "addr", addr.String(), "error", err.Error())
			}
			continue
		}
		delete(a.failed, addr)
		sockets = append(sockets, socket{addr: addr, l: l})
	}
	return sockets, nil
}

func BindListener(ctx context.Context, addr netip.AddrPort, strict bool) (net.Listener, error) {
	retryUntil := time.Now().Add(100 * time.Millisecond)
	for {
		l, err := new(net.ListenConfig).Listen(ctx, "tcp", addr.String())
		if err != nil && runtime.GOOS == "darwin" && strict && errors.Is(err, syscall.EADDRINUSE) && time.Now().Before(retryUntil) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		return l, err
	}
}

func (a *Access) activate(sockets []socket, ep *epoch) {
	for _, s := range sockets {
		var h http.Handler = http.NotFoundHandler()
		if a.d.Handler != nil {
			h = a.d.Handler(s.addr.Port())
		}
		ctx, cancel := context.WithCancel(ep.ctx)
		b := &bound{cancel: cancel, done: make(chan struct{})}
		a.listeners[s.addr] = b
		go func() {
			defer gosafe.Recover("extaccess.Access.activate")
			serve(ctx, s.l, h, b.done)
		}()
		slog.Info("external listener bound", "addr", s.addr.String())
	}
}

func (a *Access) Start(ctx context.Context, enabled bool) {
	a.startListeners(ctx, enabled, a.d.Interfaces)
}

func (a *Access) startListeners(ctx context.Context, enabled bool, list func() ([]netip.Addr, error)) {
	port := uint16(preview.DefaultProxyPort)
	if a.d.PreviewPort != nil {
		port = a.d.PreviewPort()
	}
	a.previewMu.Lock()
	if !a.previewSet {
		a.preview, a.previewSet = port, true
	}
	a.previewMu.Unlock()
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
	if err := a.enable(ctx, ips, err, false); err != nil {
		a.retryStart.Store(true)
		slog.Error("external access could not start", "error", err.Error())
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
			a.refresh(ctx, a.d.Interfaces)
		}
	}
}

func (a *Access) refresh(ctx context.Context, list func() ([]netip.Addr, error)) {
	unlock, err := a.Lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	_ = a.ensurePreviewLoopback(ctx)
	ep := a.currentEpoch()
	if ep == nil {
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
	if ep == nil {
		_ = a.enable(ctx, ips, nil, false)
		return
	}
	targets := a.targets(ips)
	for addr, b := range a.listeners {
		if _, ok := targets[addr]; ok && !b.finished() {
			continue
		}
		b.cancel()
		delete(a.listeners, addr)
	}
	if sockets, err := a.bindExternal(ctx, ips, false); err == nil {
		a.activate(sockets, ep)
	}
}

func Addresses() ([]netip.Addr, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	seen := map[netip.Addr]struct{}{}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagRunning == 0 {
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
			if ip, ok := keep(ipnet.IP); ok {
				seen[ip] = struct{}{}
			}
		}
	}
	out := slices.Collect(maps.Keys(seen))
	slices.SortFunc(out, netip.Addr.Compare)
	return out, nil
}

func keep(raw net.IP) (netip.Addr, bool) {
	ip, ok := netip.AddrFromSlice(raw)
	if !ok {
		return netip.Addr{}, false
	}
	if raw.To4() != nil {
		ip = ip.Unmap()
	}
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
		return netip.Addr{}, false
	}
	if ip.Is6() && (ip.IsLinkLocalUnicast() || ip.Is4In6()) {
		return netip.Addr{}, false
	}
	return ip, true
}
