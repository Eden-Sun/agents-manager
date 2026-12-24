package preview

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const proxyHost = "m4p"

type fakeTunnel struct {
	mu        sync.Mutex
	upstream  uint16
	gen       atomic.Uint64
	down      atomic.Bool
	openFails atomic.Bool
	opened    [][2]any
	closed    [][3]any
}

func (f *fakeTunnel) Open(_ context.Context, host string, remote uint16) (uint16, uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, [2]any{host, remote})
	if f.openFails.Load() {
		return 0, 0, errors.New("ssh -O forward failed")
	}
	return f.upstream, f.gen.Load(), nil
}

func (f *fakeTunnel) Close(_ context.Context, host string, local, remote uint16) {
	f.mu.Lock()
	f.closed = append(f.closed, [3]any{host, local, remote})
	f.mu.Unlock()
}

func (f *fakeTunnel) Generation(context.Context, string) (uint64, bool) {
	if f.down.Load() {
		return 0, false
	}
	return f.gen.Load(), true
}

func (f *fakeTunnel) setUpstream(p uint16) {
	f.mu.Lock()
	f.upstream = p
	f.mu.Unlock()
}

func (f *fakeTunnel) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.opened), len(f.closed)
}

type passAccess struct {
	lease chan struct{}
}

func (a *passAccess) Guard(next http.Handler) http.Handler { return next }

func (a *passAccess) Lease(*http.Request) <-chan struct{} {
	if a.lease == nil {
		return nil
	}
	return a.lease
}

func newTestProxy(t *testing.T) (*Proxy, *fakeTunnel) {
	t.Helper()
	ft := &fakeTunnel{}
	p, err := NewProxy(ft, &passAccess{})
	if err != nil {
		t.Fatal(err)
	}
	return p, ft
}

func send(p *Proxy, r *http.Request) *http.Response {
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, r)
	return w.Result()
}

func enterReq(tok string) *http.Request {
	return httptest.NewRequest(http.MethodGet, EnterPath+"?t="+tok, nil)
}

func openTunnel(t *testing.T, p *Proxy, bot string, remote uint16) Tunnel {
	t.Helper()
	tu, err := p.Open(context.Background(), bot, proxyHost, remote)
	if err != nil {
		t.Fatal(err)
	}
	return tu
}

func cookieFor(t *testing.T, p *Proxy, bot string) string {
	t.Helper()
	tu, _ := p.Tunnel(bot)
	tok := p.issue(bot, tu.ID, "http://127.0.0.1:7788", false)
	resp := send(p, enterReq(tok))
	if resp.StatusCode != http.StatusFound {
		t.Fatal(resp.StatusCode)
	}
	return strings.SplitN(resp.Header.Get("Set-Cookie"), ";", 2)[0]
}

func echoUpstream(t *testing.T) uint16 {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		get := func(n string) any {
			if n == "host" {
				return r.Host
			}
			if v := r.Header.Values(n); len(v) > 0 {
				return v[0]
			}
			return nil
		}
		w.Header().Set("X-Frame-Options", "DENY")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"path": r.RequestURI, "host": get("host"), "cookie": get("Cookie"),
			"authorization": get("Authorization"), "origin": get("Origin"), "xff": get("X-Forwarded-For"),
			"forwarded": get("Forwarded"), "xfh": get("X-Forwarded-Host"), "xfp": get("X-Forwarded-Proto"),
		})
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	n, _ := strconv.Atoi(port)
	return uint16(n)
}

func TestNewProxyRefusesNilDependencies(t *testing.T) {
	if _, err := NewProxy(nil, &passAccess{}); err == nil {
		t.Fatal()
	}
	if _, err := NewProxy(&fakeTunnel{}, nil); err == nil {
		t.Fatal()
	}
}

func TestATicketIsSingleUseAndExpires(t *testing.T) {
	p, _ := newTestProxy(t)
	tu := openTunnel(t, p, "b1", 5173)
	tok := p.issue("b1", tu.ID, "http://127.0.0.1:7788", false)
	first := send(p, enterReq(tok))
	if first.StatusCode != http.StatusFound || first.Header.Get("Location") != "/" {
		t.Fatal(first.StatusCode)
	}
	cookie := first.Header.Get("Set-Cookie")
	if !strings.HasPrefix(cookie, "agm_preview=") || !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "SameSite=Lax") || strings.Contains(cookie, "Secure") {
		t.Fatal(cookie)
	}
	if first.Header.Get("Cache-Control") != "no-store" || first.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatal(first.Header)
	}
	if send(p, enterReq(tok)).StatusCode != http.StatusUnauthorized {
		t.Fatal("票只能兌一次")
	}
	late := p.issue("b1", tu.ID, "http://127.0.0.1:7788", false)
	base := time.Now()
	p.now = func() time.Time { return base.Add(TicketTTL) }
	if send(p, enterReq(late)).StatusCode != http.StatusUnauthorized {
		t.Fatal("過期的票不收")
	}
}

func TestATicketRedeemedConcurrentlyIsHonouredExactlyOnce(t *testing.T) {
	p, _ := newTestProxy(t)
	tu := openTunnel(t, p, "b1", 5173)
	for round := 0; round < 50; round++ {
		tok := p.issue("b1", tu.ID, "http://127.0.0.1:7788", false)
		var wins atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if send(p, enterReq(tok)).StatusCode == http.StatusFound {
					wins.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("round %d: %d redemptions", round, wins.Load())
		}
	}
}

func TestCookieAttributesMatchTheRustFormatExactly(t *testing.T) {
	if got := SetCookie("abc", false); got != "agm_preview=abc; Path=/; HttpOnly; SameSite=Lax" {
		t.Fatal(got)
	}
	if got := SetCookie("abc", true); got != "agm_preview=abc; Path=/; HttpOnly; Secure; SameSite=None" {
		t.Fatal(got)
	}
	p, _ := newTestProxy(t)
	tu := openTunnel(t, p, "b1", 5173)
	resp := send(p, enterReq(p.issue("b1", tu.ID, "https://agm.example.ts.net", true)))
	if c := resp.Header.Get("Set-Cookie"); !strings.Contains(c, "Secure") || !strings.Contains(c, "SameSite=None") {
		t.Fatal(c)
	}
}

func TestATicketForAReplacedTunnelIsRefused(t *testing.T) {
	p, _ := newTestProxy(t)
	old := openTunnel(t, p, "b1", 5173)
	tok := p.issue("b1", old.ID, "http://127.0.0.1:7788", false)
	openTunnel(t, p, "b1", 5174)
	if send(p, enterReq(tok)).StatusCode != http.StatusUnauthorized {
		t.Fatal("換了轉發，舊票失效")
	}
	if send(p, httptest.NewRequest(http.MethodGet, EnterPath+"?x=1", nil)).StatusCode != http.StatusUnauthorized {
		t.Fatal("沒帶票")
	}
}

func TestRequestsWithoutTheCookieGet401ForHTTPAndWebsocket(t *testing.T) {
	p, _ := newTestProxy(t)
	openTunnel(t, p, "b1", 5173)
	if send(p, httptest.NewRequest(http.MethodGet, "/", nil)).StatusCode != http.StatusUnauthorized {
		t.Fatal()
	}
	ws := httptest.NewRequest(http.MethodGet, "/?token=x", nil)
	ws.Header.Set("Connection", "Upgrade")
	ws.Header.Set("Upgrade", "websocket")
	ws.Header.Set("Sec-WebSocket-Version", "13")
	ws.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	if send(p, ws).StatusCode != http.StatusUnauthorized {
		t.Fatal()
	}
	forged := httptest.NewRequest(http.MethodGet, "/", nil)
	forged.Header.Set("Cookie", "agm_preview=forged")
	if send(p, forged).StatusCode != http.StatusUnauthorized {
		t.Fatal()
	}
}

func TestTheProxyStripsItsCookieAndCredentialsAndRewritesHostForTheUpstream(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	p, ft := newTestProxy(t)
	ft.setUpstream(echoUpstream(t))
	openTunnel(t, p, "b1", 5173)
	cookie := cookieFor(t, p, "b1")
	req := httptest.NewRequest(http.MethodGet, "/@vite/client?x=1", nil)
	req.Host = "127.0.0.1:7800"
	req.Header.Set("Cookie", "theme=dark; "+cookie)
	req.Header.Set("Authorization", "Bearer ui-token")
	req.Header.Set("Proxy-Authorization", "Basic x")
	req.Header.Set("Origin", "http://127.0.0.1:7800")
	resp := send(p, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.StatusCode)
	}
	if resp.Header.Get("Content-Security-Policy") != "frame-ancestors http://127.0.0.1:7788" || resp.Header.Get("X-Frame-Options") != "" {
		t.Fatal(resp.Header)
	}
	var seen map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&seen); err != nil {
		t.Fatal(err)
	}
	if seen["path"] != "/@vite/client?x=1" || seen["host"] != "127.0.0.1:5173" || seen["origin"] != "http://127.0.0.1:5173" || seen["cookie"] != "theme=dark" || seen["authorization"] != nil {
		t.Fatal(seen)
	}
}

func TestAnAbsoluteFormRequestStillOnlyReachesTheTunnel(t *testing.T) {
	p, ft := newTestProxy(t)
	ft.setUpstream(echoUpstream(t))
	openTunnel(t, p, "b1", 5173)
	cookie := cookieFor(t, p, "b1")
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "GET http://user:pw@evil.example:81/steal?q=1 HTTP/1.1\r\nHost: evil.example:81\r\nCookie: "+cookie+"\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	var seen map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&seen); err != nil {
		t.Fatal(resp.StatusCode, err)
	}
	if seen["host"] != "127.0.0.1:5173" || seen["path"] != "/steal?q=1" {
		t.Fatal(seen)
	}
}

func TestAnUnreachableUpstreamIs502(t *testing.T) {
	p, ft := newTestProxy(t)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	_, port, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	n, _ := strconv.Atoi(port)
	ft.setUpstream(uint16(n))
	openTunnel(t, p, "b1", 5173)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", cookieFor(t, p, "b1"))
	if resp := send(p, req); resp.StatusCode != http.StatusBadGateway {
		t.Fatal(resp.StatusCode)
	}
}

func wsUpstream(t *testing.T, check func(head string)) uint16 {
	t.Helper()
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { up.Close() })
	go func() {
		s, err := up.Accept()
		if err != nil {
			return
		}
		defer s.Close()
		br := bufio.NewReader(s)
		var head strings.Builder
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			head.WriteString(line)
			if line == "\r\n" {
				break
			}
		}
		check(strings.ToLower(head.String()))
		_, _ = io.WriteString(s, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		buf := make([]byte, 4096)
		for {
			n, err := br.Read(buf)
			if err != nil {
				return
			}
			if _, err := s.Write(buf[:n]); err != nil {
				return
			}
		}
	}()
	_, port, _ := net.SplitHostPort(up.Addr().String())
	n, _ := strconv.Atoi(port)
	return uint16(n)
}

func dialWS(t *testing.T, addr, cookie string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_, _ = io.WriteString(c, "GET /hmr HTTP/1.1\r\nHost: "+addr+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nCookie: "+cookie+"\r\n\r\n")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)
	status, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(status, "HTTP/1.1 101") {
		t.Fatal(status, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	return c, br
}

func TestAWebsocketUpgradeWithTheCookieIsSplicedThrough(t *testing.T) {
	p, ft := newTestProxy(t)
	headSeen := make(chan string, 1)
	ft.setUpstream(wsUpstream(t, func(h string) { headSeen <- h }))
	openTunnel(t, p, "b1", 5173)
	cookie := cookieFor(t, p, "b1")
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	c, br := dialWS(t, srv.Listener.Addr().String(), cookie)
	if h := <-headSeen; !strings.Contains(h, "host: 127.0.0.1:5173") || strings.Contains(h, "agm_preview") {
		t.Fatal(h)
	}
	_, _ = io.WriteString(c, "ping")
	buf := make([]byte, 4)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping" {
		t.Fatal(string(buf), err)
	}
}

func TestARevokedExternalLeaseEndsTheWebsocketSplice(t *testing.T) {
	ft := &fakeTunnel{}
	acc := &passAccess{lease: make(chan struct{})}
	p, err := NewProxy(ft, acc)
	if err != nil {
		t.Fatal(err)
	}
	ft.setUpstream(wsUpstream(t, func(string) {}))
	openTunnel(t, p, "b1", 5173)
	cookie := cookieFor(t, p, "b1")
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	c, br := dialWS(t, srv.Listener.Addr().String(), cookie)
	close(acc.lease)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = br.ReadByte()
	var ne net.Error
	if err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatal("撤回外部存取後連線仍在", err)
	}
}

func TestForgettingATunnelDropsItsTicketsAndSessions(t *testing.T) {
	p, ft := newTestProxy(t)
	ft.setUpstream(echoUpstream(t))
	tu := openTunnel(t, p, "b1", 5173)
	cookie := cookieFor(t, p, "b1")
	pending := p.issue("b1", tu.ID, "http://127.0.0.1:7788", false)
	p.CloseFor(context.Background(), "b1")
	if _, closed := ft.counts(); closed != 1 {
		t.Fatal(closed)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", cookie)
	if send(p, req).StatusCode != http.StatusUnauthorized {
		t.Fatal("斷開後舊 cookie 失效")
	}
	if send(p, enterReq(pending)).StatusCode != http.StatusUnauthorized {
		t.Fatal("斷開後舊票失效")
	}
}

func TestEnsureReopensOnANewGenerationKeepingTheCookieAndForgetsOnAFailedReopen(t *testing.T) {
	ctx := context.Background()
	p, ft := newTestProxy(t)
	ft.setUpstream(echoUpstream(t))
	openTunnel(t, p, "b1", 5173)
	cookie := cookieFor(t, p, "b1")
	ft.down.Store(true)
	if p.Ensure(ctx, "b1", proxyHost, 5173) != nil {
		t.Fatal("斷線＝問不到")
	}
	ft.down.Store(false)
	if r := p.Ensure(ctx, "b1", proxyHost, 5173); r == nil || !*r {
		t.Fatal()
	}
	if opened, _ := ft.counts(); opened != 1 {
		t.Fatal("同代不重開", opened)
	}
	ft.gen.Store(2)
	if r := p.Ensure(ctx, "b1", proxyHost, 5173); r == nil || !*r {
		t.Fatal()
	}
	if opened, _ := ft.counts(); opened != 2 {
		t.Fatal("換代重開", opened)
	}
	if tu, _ := p.Tunnel("b1"); tu.Generation != 2 {
		t.Fatal(tu)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", cookie)
	if send(p, req).StatusCode != http.StatusOK {
		t.Fatal("重開後舊 cookie 繼續有效")
	}
	ft.gen.Store(3)
	ft.openFails.Store(true)
	if r := p.Ensure(ctx, "b1", proxyHost, 5173); r == nil || *r {
		t.Fatal()
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", cookie)
	if send(p, req).StatusCode != http.StatusUnauthorized {
		t.Fatal()
	}
}

func TestOriginHostDropsSchemeAndPort(t *testing.T) {
	if OriginHost("http://127.0.0.1:7788") != "127.0.0.1" || OriginHost("http://[::1]:7788") != "[::1]" || OriginHost("http://agm-box") != "agm-box" {
		t.Fatal()
	}
}

func TestUIOriginPrefersOriginAndFallsBackToHost(t *testing.T) {
	h := http.Header{}
	h.Set("Origin", "https://agm.example/")
	if o, _ := UIOrigin(h, "x"); o != "https://agm.example" {
		t.Fatal(o)
	}
	h.Set("Origin", "null")
	if _, ok := UIOrigin(h, "x"); ok {
		t.Fatal("不是 http(s) 的 Origin 不退回 Host")
	}
	if o, _ := UIOrigin(http.Header{}, "127.0.0.1:7788"); o != "http://127.0.0.1:7788" {
		t.Fatal(o)
	}
	if _, ok := UIOrigin(http.Header{}, ""); ok {
		t.Fatal()
	}
}

func TestTheProxyRefusesToShareThePortWithTheAPI(t *testing.T) {
	p, _ := newTestProxy(t)
	if p.Serve(context.Background(), 7788, 7788, nil) {
		t.Fatal()
	}
}

func proxiedSeen(t *testing.T, path string, set func(*http.Request)) map[string]any {
	t.Helper()
	p, ft := newTestProxy(t)
	ft.setUpstream(echoUpstream(t))
	openTunnel(t, p, "b1", 5173)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Cookie", cookieFor(t, p, "b1"))
	set(req)
	resp := send(p, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.StatusCode)
	}
	var seen map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&seen); err != nil {
		t.Fatal(err)
	}
	return seen
}

func TestForwardedHeadersFromAnUpstreamReverseProxyPassThroughLikeRust(t *testing.T) {
	seen := proxiedSeen(t, "/", func(r *http.Request) {
		r.Header.Set("Forwarded", "for=192.0.2.60;proto=https;host=agm.example.ts.net")
		r.Header.Set("X-Forwarded-For", "192.0.2.60")
		r.Header.Set("X-Forwarded-Host", "agm.example.ts.net")
		r.Header.Set("X-Forwarded-Proto", "https")
	})
	if seen["forwarded"] != "for=192.0.2.60;proto=https;host=agm.example.ts.net" || seen["xff"] != "192.0.2.60" || seen["xfh"] != "agm.example.ts.net" || seen["xfp"] != "https" {
		t.Fatal(seen)
	}
}

func TestTheQueryStringReachesTheUpstreamVerbatim(t *testing.T) {
	const path = "/cb?a=1;b=2&c=%zz&d=%E4%B8%AD"
	if seen := proxiedSeen(t, path, func(*http.Request) {}); seen["path"] != path {
		t.Fatal(seen["path"])
	}
}

func TestTheProxyNeverAddsForwardedHeadersOfItsOwn(t *testing.T) {
	seen := proxiedSeen(t, "/", func(*http.Request) {})
	for _, k := range []string{"forwarded", "xff", "xfh", "xfp"} {
		if seen[k] != nil {
			t.Fatalf("%s = %v", k, seen[k])
		}
	}
}

func TestSnapshotProxyNeverForwardsEvenWithAnAuthorizedSession(t *testing.T) {
	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	addr := upstream.Listener.Addr().(*net.TCPAddr)
	tunnels := &fakeTunnel{upstream: uint16(addr.Port)}
	p, err := NewSnapshotProxy(tunnels, &passAccess{})
	if err != nil {
		t.Fatal(err)
	}
	openTunnel(t, p, "fixture", uint16(addr.Port))
	cookie := cookieFor(t, p, "fixture")
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", cookie)
	resp := send(p, req)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || hits.Load() != 0 {
		t.Fatalf("snapshot response = %d, fake upstream hits = %d", resp.StatusCode, hits.Load())
	}
}

func holdingUpstream(t *testing.T) (uint16, chan struct{}, func()) {
	t.Helper()
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			started <- struct{}{}
			<-release
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(free)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	n, _ := strconv.Atoi(port)
	return uint16(n), started, free
}

func getWithCookie(p *Proxy, path, cookie string) *http.Response {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Cookie", cookie)
	return send(p, r)
}

func TestAnIdlePreviewSessionExpiresAndAFreshTicketRestoresIt(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	p, ft := newTestProxy(t)
	ft.setUpstream(echoUpstream(t))
	tu := openTunnel(t, p, "b1", 5173)
	base := time.Now()
	clock := base
	p.now = func() time.Time { return clock }
	cookie := cookieFor(t, p, "b1")

	clock = base.Add(29 * time.Minute)
	if getWithCookie(p, "/", cookie).StatusCode == http.StatusUnauthorized {
		t.Fatal("a session used 29 minutes ago must still work")
	}
	clock = base.Add(58 * time.Minute)
	if getWithCookie(p, "/", cookie).StatusCode == http.StatusUnauthorized {
		t.Fatal("a request must renew the session")
	}
	clock = base.Add(88 * time.Minute)
	if getWithCookie(p, "/", cookie).StatusCode != http.StatusUnauthorized {
		t.Fatal("an idle session must expire")
	}
	if send(p, enterReq(p.issue("b1", tu.ID, "http://127.0.0.1:7788", false))).StatusCode != http.StatusFound {
		t.Fatal("a fresh ticket must restore the preview")
	}
}

func TestAPreviewWithALiveConnectionIsNotExpired(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	p, ft := newTestProxy(t)
	up, started, free := holdingUpstream(t)
	ft.setUpstream(up)
	openTunnel(t, p, "b1", 5173)
	base := time.Now()
	clock := base
	p.now = func() time.Time { return clock }
	cookie := cookieFor(t, p, "b1")

	done := make(chan int, 1)
	go func() { done <- getWithCookie(p, "/hold", cookie).StatusCode }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the held request never reached the upstream")
	}
	clock = base.Add(2 * time.Hour)
	if getWithCookie(p, "/ping", cookie).StatusCode == http.StatusUnauthorized {
		t.Fatal("a preview with a live connection must not expire")
	}
	free()
	if <-done != http.StatusOK {
		t.Fatal("the held request must finish")
	}
	clock = clock.Add(31 * time.Minute)
	if getWithCookie(p, "/ping", cookie).StatusCode != http.StatusUnauthorized {
		t.Fatal("once the connection is gone the idle session expires")
	}
}

func TestTheCapEvictsTheLongestIdleSessionAndNeverALiveOne(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	p, ft := newTestProxy(t)
	up, started, free := holdingUpstream(t)
	ft.setUpstream(up)
	openTunnel(t, p, "b1", 5173)
	base := time.Now()
	clock := base
	p.now = func() time.Time { return clock }
	oldest := cookieFor(t, p, "b1")

	done := make(chan int, 1)
	go func() { done <- getWithCookie(p, "/hold", oldest).StatusCode }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the held request never reached the upstream")
	}
	cookies := []string{oldest}
	for i := 1; i < 64; i++ {
		clock = base.Add(time.Duration(i) * time.Second)
		cookies = append(cookies, cookieFor(t, p, "b1"))
	}
	clock = base.Add(time.Minute)
	extra := cookieFor(t, p, "b1")

	if getWithCookie(p, "/ping", cookies[1]).StatusCode != http.StatusUnauthorized {
		t.Fatal("the longest idle session must be evicted once the cap is reached")
	}
	if getWithCookie(p, "/ping", cookies[2]).StatusCode == http.StatusUnauthorized {
		t.Fatal("a newer idle session must survive the eviction")
	}
	if getWithCookie(p, "/ping", extra).StatusCode == http.StatusUnauthorized {
		t.Fatal("the new session must work")
	}
	if getWithCookie(p, "/ping", oldest).StatusCode == http.StatusUnauthorized {
		t.Fatal("a session with a live connection must never be evicted")
	}
	free()
	<-done
}
