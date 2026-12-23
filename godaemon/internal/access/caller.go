package access

import (
	"context"
	"net/http"
	"net/netip"
)

type callerKey struct{}

type caller struct {
	peer  netip.Addr
	known bool
	state func() State
	extra []string
}

func clientPeer(remoteAddr string) (netip.Addr, bool) {
	connect, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	return connect.Addr().Unmap(), true
}

func withCaller(r *http.Request, o Options, extra []string) *http.Request {
	if _, ok := r.Context().Value(callerKey{}).(caller); ok {
		return r
	}
	peer, known := clientPeer(r.RemoteAddr)
	return r.WithContext(context.WithValue(r.Context(), callerKey{}, caller{peer: peer, known: known, state: o.ExternalState, extra: extra}))
}

func CallerIsLocal(r *http.Request) bool {
	c, ok := r.Context().Value(callerKey{}).(caller)
	if !ok || !c.known {
		return false
	}
	origins := r.Header.Values("Origin")
	if c.peer.IsLoopback() && originOK(r.Host, origins, false, c.extra) {
		return true
	}
	return c.state != nil && c.state() == Enabled && originOK(r.Host, origins, true, c.extra)
}
