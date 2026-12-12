package access

import (
	"context"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
)

const (
	ClientAddrHeader    = "X-AM-Client-Addr"
	GatewaySecretHeader = "X-AM-Gateway-Secret"
)

type Gateway struct {
	Addr   string
	Secret string
}

type gatewayKey struct{}

func GatewayFrom(ctx context.Context) (Gateway, bool) {
	g, ok := ctx.Value(gatewayKey{}).(Gateway)
	return g, ok
}

type State int

const (
	Disabled State = iota
	Enabled
	Deferred
)

type Options struct {
	ExternalState func() State
	GatewaySecret string
	ExtraHosts    []string
	Upstream      http.Handler
}

func FromEnv(externalState func() State, upstream http.Handler) Options {
	return Options{
		ExternalState: externalState,
		GatewaySecret: os.Getenv("AM_GATEWAY_SECRET"),
		ExtraHosts:    ParseHosts(os.Getenv("AM_ALLOWED_HOSTS")),
		Upstream:      upstream,
	}
}

func ParseHosts(raw string) []string {
	var out []string
	for _, h := range strings.Split(raw, ",") {
		if h = asciiLower(strings.TrimSpace(h)); h != "" {
			out = append(out, h)
		}
	}
	return out
}

func Guard(o Options) func(http.Handler) http.Handler {
	extra := make([]string, 0, len(o.ExtraHosts))
	for _, h := range o.ExtraHosts {
		extra = append(extra, asciiLower(h))
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origins := r.Header.Values("Origin")
			outside := external(r)
			state := Disabled
			if outside || !originOK(r.Host, origins, false, extra) {
				state = o.ExternalState()
			}
			lan := state != Disabled
			if !originOK(r.Host, origins, lan, extra) {
				writeDenied(w, `{"error":"bad origin"}`)
				return
			}
			if outside && !lan {
				writeDenied(w, `{"error":"external_access_disabled"}`)
				return
			}
			r = withCaller(r, o, extra)
			r.Header.Del(ClientAddrHeader)
			r.Header.Del(GatewaySecretHeader)
			if o.GatewaySecret != "" {
				r = r.WithContext(context.WithValue(r.Context(), gatewayKey{}, Gateway{Addr: r.RemoteAddr, Secret: o.GatewaySecret}))
			}
			if state == Deferred {
				if o.Upstream == nil {
					writeDenied(w, `{"error":"external_access_disabled"}`)
					return
				}
				o.Upstream.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func writeDenied(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(body))
}

func external(r *http.Request) bool {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !ap.Addr().Unmap().IsLoopback() {
		return true
	}
	return !isLoopbackHost(r.Host)
}

func originOK(host string, origins []string, allowLAN bool, extra []string) bool {
	nameOK := func(authority string) bool {
		if allowLAN {
			return lanHostOK(authority, extra)
		}
		return isLoopbackHost(authority)
	}
	if !nameOK(host) {
		return false
	}
	if len(origins) == 0 {
		return true
	}
	rest, ok := strings.CutPrefix(origins[0], "http://")
	if !ok {
		rest, ok = strings.CutPrefix(origins[0], "https://")
	}
	if !ok || strings.ContainsAny(rest, "/@") {
		return false
	}
	return nameOK(rest)
}

func isLoopbackHost(authority string) bool {
	switch asciiLower(hostPart(strings.TrimSpace(authority))) {
	case "127.0.0.1", "localhost", "[::1]":
		return true
	}
	return false
}

func lanHostOK(authority string, extra []string) bool {
	host := asciiLower(hostPart(strings.TrimSpace(authority)))
	if host == "" {
		return false
	}
	if inner, ok := strings.CutPrefix(host, "["); ok {
		if inner, ok := strings.CutSuffix(inner, "]"); ok {
			a, err := netip.ParseAddr(inner)
			return err == nil && a.Is6() && a.Zone() == ""
		}
	}
	if a, err := netip.ParseAddr(host); err == nil && a.Is4() {
		return true
	}
	if host == "localhost" || slices.Contains(extra, host) {
		return true
	}
	if !strings.Contains(host, ".") {
		return allLabelBytes(host)
	}
	for _, suffix := range []string{".local", ".ts.net", ".home.arpa", ".lan", ".internal", ".localdomain"} {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return true
		}
	}
	return false
}

func hostPart(a string) string {
	i := strings.LastIndexByte(a, ':')
	if i < 0 {
		return a
	}
	tail := a[i+1:]
	if tail == "" || !allDigits(tail) {
		return a
	}
	return a[:i]
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func allLabelBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func OriginOK(host string, origins []string, allowLAN bool, extra []string) bool {
	return originOK(host, origins, allowLAN, extra)
}

func IsExternal(r *http.Request) bool {
	return external(r)
}
