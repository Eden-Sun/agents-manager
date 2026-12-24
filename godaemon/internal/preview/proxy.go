package preview

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/httpsrv"
)

const (
	EnterPath        = "/__agm_preview/enter"
	CookieName       = "agm_preview"
	TicketTTL        = 60 * time.Second
	DefaultProxyPort = 7800
	connectTimeout   = 10 * time.Second
	sessionIdle      = 30 * time.Minute
	maxSessions      = 64
)

type Tunnel struct {
	ID         string
	Host       string
	LocalPort  uint16
	RemotePort uint16
	Generation uint64
}

type TunnelOps interface {
	Open(ctx context.Context, host string, remote uint16) (uint16, uint64, error)
	Close(ctx context.Context, host string, local, remote uint16)
	Generation(ctx context.Context, host string) (uint64, bool)
}

type ExternalAccess interface {
	Guard(next http.Handler) http.Handler
	Lease(r *http.Request) <-chan struct{}
}

type ticket struct {
	botID       string
	tunnelID    string
	origin      string
	secure      bool
	expires     time.Time
	fileSession string
	fileRel     string
}

type session struct {
	tunnelID string
	origin   string
	seen     time.Time
	active   int
}

func (s *session) expired(now time.Time) bool {
	return s.active == 0 && now.Sub(s.seen) >= sessionIdle
}

type proxyState struct {
	mu           sync.Mutex
	tunnels      map[string]Tunnel
	tickets      map[string]ticket
	sessions     map[string]*session
	fileSessions map[string]*fileSession
}

type Proxy struct {
	ops    TunnelOps
	access ExternalAccess
	now    func() time.Time
	random io.Reader
	st     *proxyState
	files  FileSource

	transport *http.Transport
}

func NewProxy(ops TunnelOps, access ExternalAccess) (*Proxy, error) {
	return newProxy(ops, access, false)
}

func NewSnapshotProxy(ops TunnelOps, access ExternalAccess) (*Proxy, error) {
	return newProxy(ops, access, true)
}

func newProxy(ops TunnelOps, access ExternalAccess, snapshotOnly bool) (*Proxy, error) {
	if ops == nil || access == nil {
		return nil, errors.New("preview.NewProxy：TunnelOps 與 ExternalAccess 必填")
	}
	p := &Proxy{
		ops:    ops,
		access: access,
		now:    time.Now,
		random: rand.Reader,
		st:     &proxyState{tunnels: map[string]Tunnel{}, tickets: map[string]ticket{}, sessions: map[string]*session{}, fileSessions: map[string]*fileSession{}},
	}
	if snapshotOnly {
		return p, nil
	}
	p.transport = &http.Transport{
		Proxy:              nil,
		DialContext:        dialTunnel,
		DisableKeepAlives:  true,
		DisableCompression: true,
	}
	return p, nil
}

func (p Proxy) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "preview.Proxy{redacted}")
}

type dialKey struct{}

func dialTunnel(ctx context.Context, _, _ string) (net.Conn, error) {
	port, ok := ctx.Value(dialKey{}).(uint16)
	if !ok {
		return nil, errors.New("preview proxy: no tunnel for this request")
	}
	d := net.Dialer{Timeout: connectTimeout}
	return d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
}

func (p *Proxy) randomToken() string {
	var b [32]byte
	if _, err := io.ReadFull(p.random, b[:]); err != nil {
		panic("preview proxy: crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

func (p *Proxy) Tunnel(botID string) (Tunnel, bool) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	t, ok := p.st.tunnels[botID]
	return t, ok
}

func (p *Proxy) tunnelByIDLocked(id string) (Tunnel, bool) {
	for _, t := range p.st.tunnels {
		if t.ID == id {
			return t, true
		}
	}
	return Tunnel{}, false
}

func (p *Proxy) forget(botID string) (Tunnel, bool) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	t, ok := p.st.tunnels[botID]
	if !ok {
		return Tunnel{}, false
	}
	delete(p.st.tunnels, botID)
	for k, v := range p.st.tickets {
		if v.tunnelID == t.ID {
			delete(p.st.tickets, k)
		}
	}
	for k, v := range p.st.sessions {
		if v.tunnelID == t.ID {
			delete(p.st.sessions, k)
		}
	}
	return t, true
}

func (p *Proxy) redeem(tok string) (string, bool, bool) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	k, ok := p.st.tickets[tok]
	if !ok {
		return "", false, false
	}
	delete(p.st.tickets, tok)
	if !p.now().Before(k.expires) {
		return "", false, false
	}
	if t, ok := p.st.tunnels[k.botID]; !ok || t.ID != k.tunnelID {
		return "", false, false
	}
	now := p.now()
	p.sweepLocked(now, 1)
	sess := p.randomToken()
	p.st.sessions[sess] = &session{tunnelID: k.tunnelID, origin: k.origin, seen: now}
	return sess, k.secure, true
}

func (p *Proxy) sweepLocked(now time.Time, room int) {
	for k, s := range p.st.sessions {
		if s.expired(now) {
			delete(p.st.sessions, k)
		}
	}
	for len(p.st.sessions)+room > maxSessions {
		var victim string
		var oldest *session
		for k, s := range p.st.sessions {
			if s.active == 0 && (oldest == nil || s.seen.Before(oldest.seen)) {
				victim, oldest = k, s
			}
		}
		if oldest == nil {
			return
		}
		delete(p.st.sessions, victim)
	}
}

func (p *Proxy) release(s *session) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	s.active--
	s.seen = p.now()
}

func (p *Proxy) issue(botID, tunnelID, origin string, secure bool) string {
	tok := p.randomToken()
	now := p.now()
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	for k, v := range p.st.tickets {
		if !now.Before(v.expires) {
			delete(p.st.tickets, k)
		}
	}
	p.sweepLocked(now, 0)
	p.st.tickets[tok] = ticket{botID: botID, tunnelID: tunnelID, origin: origin, secure: secure, expires: now.Add(TicketTTL)}
	return tok
}

func (p *Proxy) Open(ctx context.Context, botID, host string, remotePort uint16) (Tunnel, error) {
	p.CloseFor(ctx, botID)
	local, gen, err := p.ops.Open(ctx, host, remotePort)
	if err != nil {
		return Tunnel{}, upstreamErr(fmt.Sprintf("cannot forward %s:127.0.0.1:%d: %v", host, remotePort, err))
	}
	t := Tunnel{ID: p.randomToken(), Host: host, LocalPort: local, RemotePort: remotePort, Generation: gen}
	p.st.mu.Lock()
	p.st.tunnels[botID] = t
	p.st.mu.Unlock()
	return t, nil
}

func (p *Proxy) CloseFor(ctx context.Context, botID string) {
	if t, ok := p.forget(botID); ok {
		p.ops.Close(ctx, t.Host, t.LocalPort, t.RemotePort)
	}
}

func (p *Proxy) Ensure(ctx context.Context, botID, host string, remotePort uint16) *bool {
	gen, ok := p.ops.Generation(ctx, host)
	if !ok {
		return nil
	}
	cur, has := p.Tunnel(botID)
	if has && cur.Generation == gen && cur.Host == host && cur.RemotePort == remotePort {
		return boolPtr(true)
	}
	if has {
		p.ops.Close(ctx, cur.Host, cur.LocalPort, cur.RemotePort)
	}
	local, gen, err := p.ops.Open(ctx, host, remotePort)
	if err != nil {
		slog.Warn("preview proxy: cannot re-open the SSH forward", "bot", botID, "host", host, "remote_port", remotePort, "error", err)
		p.forget(botID)
		return boolPtr(false)
	}
	id := ""
	if has {
		id = cur.ID
	} else {
		id = p.randomToken()
	}
	p.st.mu.Lock()
	p.st.tunnels[botID] = Tunnel{ID: id, Host: host, LocalPort: local, RemotePort: remotePort, Generation: gen}
	p.st.mu.Unlock()
	return boolPtr(true)
}

func headerStr(h http.Header, name string) (string, bool) {
	vs := h.Values(name)
	if len(vs) == 0 || !visibleASCII(vs[0]) {
		return "", false
	}
	v := strings.TrimFunc(vs[0], isRustWhitespace)
	return v, v != ""
}

func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !(b == '\t' || (b >= 32 && b < 127)) {
			return false
		}
	}
	return true
}

func UIOrigin(h http.Header, host string) (string, bool) {
	if o, ok := headerStr(h, "Origin"); ok {
		if strings.HasPrefix(o, "http://") || strings.HasPrefix(o, "https://") {
			return strings.TrimRight(o, "/"), true
		}
		return "", false
	}
	hh := http.Header{}
	if host != "" {
		hh.Set("Host", host)
	} else if v := h.Values("Host"); len(v) > 0 {
		hh["Host"] = v
	}
	if v, ok := headerStr(hh, "Host"); ok {
		return "http://" + v, true
	}
	return "", false
}

func OriginHost(origin string) string {
	rest := origin
	if _, r, ok := strings.Cut(origin, "://"); ok {
		rest = r
	}
	if strings.HasPrefix(rest, "[") {
		if i := strings.Index(rest, "]"); i >= 0 {
			return rest[:i+1]
		}
		return rest
	}
	if i := strings.LastIndex(rest, ":"); i >= 0 && allDigits(rest[i+1:]) {
		return rest[:i]
	}
	return rest
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func SetCookie(token string, secure bool) string {
	flags := "SameSite=Lax"
	if secure {
		flags = "Secure; SameSite=None"
	}
	return CookieName + "=" + token + "; Path=/; HttpOnly; " + flags
}

func cookieToken(h http.Header) (string, bool) {
	for _, v := range h.Values("Cookie") {
		if !visibleASCII(v) {
			continue
		}
		for _, kv := range strings.Split(v, ";") {
			k, val, ok := strings.Cut(strings.TrimFunc(kv, isRustWhitespace), "=")
			if ok && k == CookieName {
				return val, true
			}
		}
	}
	return "", false
}

func SanitizeRequestHeaders(h http.Header, remotePort uint16) string {
	upstream := "127.0.0.1:" + strconv.Itoa(int(remotePort))
	var kept []string
	for _, v := range h.Values("Cookie") {
		if !visibleASCII(v) {
			continue
		}
		for _, kv := range strings.Split(v, ";") {
			kv = strings.TrimFunc(kv, isRustWhitespace)
			if kv == "" {
				continue
			}
			if k, _, ok := strings.Cut(kv, "="); ok && k == CookieName {
				continue
			}
			kept = append(kept, kv)
		}
	}
	h.Del("Cookie")
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
	h.Del("Authorization")
	h.Del("Proxy-Authorization")
	h.Del("Host")
	if _, ok := h["Origin"]; ok {
		h.Set("Origin", "http://"+upstream)
	}
	return upstream
}

func plain(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, msg)
}

func (p *Proxy) Handler() http.Handler {
	return p.access.Guard(http.HandlerFunc(p.serve))
}

func (p *Proxy) enter(w http.ResponseWriter, rawQuery string) {
	tok, found := "", false
	for _, kv := range strings.Split(rawQuery, "&") {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "t" {
			tok, found = v, true
			break
		}
	}
	sess, secure, ok := "", false, false
	if found {
		if sid, rel, isFile, fileOK := p.takeFileTicket(tok); isFile {
			if !fileOK {
				plain(w, http.StatusUnauthorized, "預覽票無效或已過期，回 AG Man 重新開預覽。")
				return
			}
			h := w.Header()
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cache-Control", "no-store")
			h.Set("Location", FilePrefix+sid+"/"+escapedRel(rel))
			plain(w, http.StatusFound, "")
			return
		}
		sess, secure, ok = p.redeem(tok)
	}
	if !ok {
		plain(w, http.StatusUnauthorized, "預覽票無效或已過期，回 AG Man 重新開預覽。")
		return
	}
	w.Header().Set("Location", "/")
	w.Header().Set("Set-Cookie", SetCookie(sess, secure))
	plain(w, http.StatusFound, "")
}

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.EscapedPath() == EnterPath {
		p.enter(w, r.URL.RawQuery)
		return
	}
	if strings.HasPrefix(r.URL.Path, FilePrefix) {
		p.serveFile(w, r)
		return
	}
	tok, ok := cookieToken(r.Header)
	if !ok {
		plain(w, http.StatusUnauthorized, "沒有預覽授權：從 AG Man 的預覽面板開啟。")
		return
	}
	p.st.mu.Lock()
	s, ok := p.st.sessions[tok]
	var t Tunnel
	var live bool
	if ok && s.expired(p.now()) {
		delete(p.st.sessions, tok)
		ok = false
	}
	if ok {
		t, live = p.tunnelByIDLocked(s.tunnelID)
		s.seen = p.now()
		if live {
			s.active++
		}
	}
	p.st.mu.Unlock()
	if !ok {
		plain(w, http.StatusUnauthorized, "預覽授權已失效：從 AG Man 的預覽面板重新開啟。")
		return
	}
	if !live {
		plain(w, http.StatusGone, "這個預覽已經關了。")
		return
	}
	defer p.release(s)
	p.forward(w, r, t, s.origin)
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, t Tunnel, origin string) {
	if p.transport == nil {
		plain(w, http.StatusServiceUnavailable, "預覽代理無法使用。")
		return
	}
	base, cancel := context.WithCancel(r.Context())
	defer cancel()
	if lease := p.access.Lease(r); lease != nil {
		go func() {
			select {
			case <-lease:
				cancel()
			case <-base.Done():
			}
		}()
	}
	ctx := context.WithValue(base, dialKey{}, t.LocalPort)
	target := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(t.LocalPort)))
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			upstream := SanitizeRequestHeaders(pr.Out.Header, t.RemotePort)
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = target
			pr.Out.URL.User = nil
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = upstream
			for _, h := range forwardedHeaders {
				if v, ok := pr.In.Header[h]; ok {
					pr.Out.Header[h] = append([]string(nil), v...)
				}
			}
		},
		Transport:     p.transport,
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("X-Frame-Options")
			if v := "frame-ancestors " + origin; validHeaderValue(v) {
				resp.Header.Set("Content-Security-Policy", v)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			slog.Warn("preview proxy: upstream request failed", "host", t.Host, "remote", t.RemotePort, "error", err)
			plain(w, http.StatusBadGateway, "連不到遠端的 dev server。")
		},
	}
	rp.ServeHTTP(w, r.WithContext(ctx))
}

var forwardedHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"}

func validHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		b := v[i]
		if b != '\t' && (b < 32 || b == 127) {
			return false
		}
	}
	return true
}

func (p *Proxy) Serve(ctx context.Context, port, apiPort uint16, onReady func()) bool {
	if p.transport == nil {
		return false
	}
	if port == apiPort {
		slog.Error("preview proxy not started: [preview] proxy_port must differ from the management API port", "port", port)
		return false
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port)))
	l, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("preview proxy not started: bind failed", "addr", addr, "error", err)
		return false
	}
	slog.Info("preview proxy listening", "addr", addr)
	if onReady != nil {
		onReady()
	}
	srv := &http.Server{Handler: p.Handler(), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: httpsrv.IdleTimeout}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("preview proxy stopped", "error", err)
		}
	}()
	return true
}
