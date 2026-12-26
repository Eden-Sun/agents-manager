package ws

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shellstream"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

type streamSource struct {
	mu      sync.Mutex
	program string
	screens map[string]string
	calls   int
}

func (s *streamSource) touch(pane string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	text, ok := s.screens[pane]
	if !ok {
		return "", &ports.LcError{Kind: ports.LcNotFound, Message: "shell /run/secret"}
	}
	return text, nil
}

func (s *streamSource) ObserveCmd(_ context.Context, _, pane string, cols, rows uint32) (herdr.ObserveCmd, error) {
	if _, err := s.touch(pane); err != nil {
		return herdr.ObserveCmd{}, err
	}
	return herdr.LocalObserveCmd(s.program, "/nonexistent/herdr.sock", pane, cols, rows), nil
}

func (s *streamSource) ReadQuick(_ context.Context, _, pane string, _ uint32) (string, error) {
	return s.touch(pane)
}

func (s *streamSource) GeometryChecked(_ context.Context, _, pane string) (*uint32, *uint32, error) {
	if _, err := s.touch(pane); err != nil {
		return nil, nil, err
	}
	c, r := uint32(80), uint32(24)
	return &c, &r, nil
}

func (s *streamSource) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

const helloThenHang = `printf '{"type":"terminal.frame","seq":1,"encoding":"ansi","width":%s,"height":%s,"full":true,"bytes":"aGVsbG8="}\n' "$6" "$8"; exec sleep 30`

type streamRig struct {
	h       *Handler
	src     *streamSource
	bg      *appstate.Background
	tickets *wsticket.Store
	url     string
}

func newStreamRig(t *testing.T, o Options) *streamRig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "observe.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+helloThenHang+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := &streamSource{program: path, screens: map[string]string{"w1:p1": "unused"}}
	hubCtx, stopHub := context.WithCancel(context.Background())
	o.Bus = eventbus.NewBus()
	o.Background = appstate.NewBackground()
	if o.UIToken == nil {
		o.UIToken = auth.Fixed("test-token")
	}
	if o.Tickets == nil {
		o.Tickets = wsticket.New()
	}
	o.ShellStream = shellstream.NewHub(shellstream.Options{Source: src, Background: hubCtx})
	h, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/ws", h)
	mux.HandleFunc("/api/hosts/{name}/shells/{pane_id}/stream", h.ServeShellStream)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		o.Background.Stop()
		if left := o.Background.WaitFor(5 * time.Second); left != nil {
			t.Errorf("tasks left running: %v", left)
		}
		stopHub()
		srv.Close()
	})
	return &streamRig{h: h, src: src, bg: o.Background, tickets: o.Tickets, url: srv.URL}
}

func (r *streamRig) mint(t *testing.T, bind wsticket.Binding) string {
	t.Helper()
	tok, err := r.h.o.UIToken.Current()
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.tickets.Mint(bind, "user", "", tok)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (r *streamRig) dial(t *testing.T, pane, query string) *websocket.Conn {
	t.Helper()
	ticket := r.mint(t, wsticket.Binding{Purpose: wsticket.PurposeShell, Host: "local", PaneID: pane})
	conn, _, err := websocket.Dial(ctxT(t), r.url+"/api/hosts/local/shells/"+pane+"/stream?ticket="+ticket+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(-1)
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func closedSoon(c *websocket.Conn) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		if _, _, err := c.Read(ctx); err != nil {
			return ctx.Err() == nil
		}
	}
}

func readText(t *testing.T, c *websocket.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	kind, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("5 秒內要有一幀: %v", err)
	}
	if kind != websocket.MessageText {
		t.Fatalf("文字幀: %v", kind)
	}
	return string(data)
}

func TestTheSocketSendsRawFramesAtTheClientSizeAndRefusesBadParams(t *testing.T) {
	r := newStreamRig(t, Options{})
	c := r.dial(t, "w1:p1", "&source=visible&format=ansi")
	if err := c.Write(ctxT(t), websocket.MessageText, []byte(`{"type":"size","cols":100,"rows":30}`)); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, c); got != `{"cols":100,"data":"aGVsbG8=","full":true,"rows":30,"seq":1,"type":"raw"}` {
		t.Fatalf("照 client 送的尺寸: %s", got)
	}
	for query, want := range map[string]string{
		"&format=text":                `{"code":"bad_format","type":"error"}`,
		"&source=recent&format=text":  `{"code":"bad_format","type":"error"}`,
		"&source=recent":              `{"code":"bad_source","type":"error"}`,
		"&source=recent&format=ansi":  `{"code":"bad_source","type":"error"}`,
		"&format=ansi&format=html":    `{"code":"bad_format","type":"error"}`,
		"&source=visible&source=x":    `{"code":"bad_source","type":"error"}`,
		"&source=&format=ansi":        `{"code":"bad_source","type":"error"}`,
		"&source=visible&format=ANSI": `{"code":"bad_format","type":"error"}`,
	} {
		before := r.src.count()
		bad := r.dial(t, "w1:p1", query)
		if got := readText(t, bad); got != want {
			t.Errorf("%s: %s want %s", query, got, want)
		}
		if !closedSoon(bad) {
			t.Errorf("%s: 錯誤幀後關閉", query)
		}
		if r.src.count() != before {
			t.Errorf("%s: 參數錯不碰 herdr", query)
		}
	}
}

func TestTheSocketUsesTheDefaultSizeWhenTheClientSendsNone(t *testing.T) {
	r := newStreamRig(t, Options{})
	c := r.dial(t, "w1:p1", "")
	if got := readText(t, c); got != `{"cols":80,"data":"aGVsbG8=","full":true,"rows":24,"seq":1,"type":"raw"}` {
		t.Fatalf("舊 client 不送 size 也能用: %s", got)
	}
}

func TestASizeChangeSwitchesToThatSizesStreamAndIgnoresNoise(t *testing.T) {
	r := newStreamRig(t, Options{})
	c := r.dial(t, "w1:p1", "")
	readText(t, c)
	for _, noise := range []string{`{"type":"size","cols":80,"rows":24}`, `{"type":"size","cols":0,"rows":5}`, `hello`} {
		if err := c.Write(ctxT(t), websocket.MessageText, []byte(noise)); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Write(ctxT(t), websocket.MessageBinary, []byte(`{"type":"size","cols":90,"rows":20}`)); err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctxT(t), websocket.MessageText, []byte(`{"type":"size","cols":120,"rows":40}`)); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, c); got != `{"cols":120,"data":"aGVsbG8=","full":true,"rows":40,"seq":1,"type":"raw"}` {
		t.Fatalf("換成新尺寸的串流，seq 從那條串流算: %s", got)
	}
	k := shellstream.Key{Host: "local", PaneID: "w1:p1", Cols: 80, Rows: 24}
	eventually(t, "舊尺寸沒人看就收掉", func() bool { return !r.h.o.ShellStream.Watching(k) })
}

func TestAPaneThatIsNotThereGetsAnErrorFrameWithoutTheMessage(t *testing.T) {
	r := newStreamRig(t, Options{})
	c := r.dial(t, "gone", "")
	if got := readText(t, c); got != `{"code":"not_found","type":"error"}` {
		t.Fatalf("不把內部訊息送到瀏覽器: %s", got)
	}
	if !closedSoon(c) {
		t.Fatal("錯誤幀後關閉")
	}
	eventually(t, "released", func() bool { return r.h.Connections() == 0 })
}

func TestTheStreamSharesTheWebSocketCapAndReleasesItsSlot(t *testing.T) {
	r := newStreamRig(t, Options{MaxConnections: 2})
	first := r.dial(t, "w1:p1", "")
	readText(t, first)
	evRig := r.url + "/ws?ticket=" + r.mint(t, wsticket.Binding{Purpose: wsticket.PurposeWS})
	events, _, err := websocket.Dial(ctxT(t), evRig, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.CloseNow() })
	shellTicket := r.mint(t, wsticket.Binding{Purpose: wsticket.PurposeShell, Host: "local", PaneID: "w1:p1"})
	_, resp, err := websocket.Dial(ctxT(t), r.url+"/api/hosts/local/shells/w1:p1/stream?ticket="+shellTicket, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("與 /ws 共用上限: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "too many websocket connections" {
		t.Fatalf("%q", body)
	}
	_ = first.CloseNow()
	eventually(t, "slot released", func() bool { return r.h.Connections() == 1 })
	r.dial(t, "w1:p1", "")
}

func TestTheStreamRejectionsMatchRust(t *testing.T) {
	r := newStreamRig(t, Options{})
	upgrade := map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="}
	cases := []struct {
		name, method, path, query string
		set                       map[string]string
		drop                      string
		status                    int
		body                      string
	}{
		{"method", "POST", "w1:p1", "token=test-token", nil, "", 405, "Request method must be `GET`"},
		{"connection", "GET", "w1:p1", "token=test-token", nil, "Connection", 400, "Connection header did not include 'upgrade'"},
		{"upgrade", "GET", "w1:p1", "token=test-token", nil, "Upgrade", 400, "`Upgrade` header did not include 'websocket'"},
		{"key", "GET", "w1:p1", "token=test-token", nil, "Sec-WebSocket-Key", 400, "`Sec-WebSocket-Key` header missing"},
		{"version", "GET", "w1:p1", "token=test-token", nil, "Sec-WebSocket-Version", 400, "`Sec-WebSocket-Version` header did not include '13'"},
		{"origin", "GET", "w1:p1", "token=test-token", map[string]string{"Origin": "http://evil.example"}, "", 403, "bad origin"},
		{"origin before credentials", "GET", "w1:p1", "", map[string]string{"Origin": "http://evil.example", "X-AM-Bot-Id": "b"}, "", 403, "bad origin"},
		{"bot header", "GET", "w1:p1", "token=test-token", map[string]string{"X-AM-Bot-Id": ""}, "", 401, "mixed credentials"},
		{"service header", "GET", "w1:p1", "token=test-token", map[string]string{"X-AM-Service-Id": "x"}, "", 401, "mixed credentials"},
		{"child header", "GET", "w1:p1", "token=test-token", map[string]string{"X-AM-Child-Spawn-Id": "x"}, "", 401, "mixed credentials"},
		{"credentials before token", "GET", "w1:p1", "", map[string]string{"X-AM-Bot-Token": "x"}, "", 401, "mixed credentials"},
		{"no token", "GET", "w1:p1", "", nil, "", 401, "bad token"},
		{"header token only", "GET", "w1:p1", "", map[string]string{"X-AM-Token": "test-token"}, "", 401, "bad token"},
		{"last token wins", "GET", "w1:p1", "token=test-token&token=nope", nil, "", 401, "bad token"},
		{"token before params", "GET", "w1:p1", "format=text", nil, "", 401, "bad token"},
		{"bad utf-8 name", "GET", "w1:p1", "token=test-token", nil, "", 400, "Invalid URL: Invalid UTF-8 in `name`"},
		{"bad utf-8 pane", "GET", "%ff", "", nil, "Upgrade", 400, "Invalid URL: Invalid UTF-8 in `pane_id`"},
	}
	for _, c := range cases {
		host := "local"
		if c.name == "bad utf-8 name" {
			host = "%c3%28"
		}
		req, err := http.NewRequestWithContext(ctxT(t), c.method, r.url+"/api/hosts/"+host+"/shells/"+c.path+"/stream?"+c.query, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range upgrade {
			if k != c.drop {
				req.Header.Set(k, v)
			}
		}
		for k, v := range c.set {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(c.name, err)
		}
		if resp.StatusCode == http.StatusSwitchingProtocols {
			_ = resp.Body.Close()
			t.Errorf("%s: upgraded, want %d %q", c.name, c.status, c.body)
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != c.status || string(body) != c.body {
			t.Errorf("%s: %d %q, want %d %q", c.name, resp.StatusCode, body, c.status, c.body)
		}
	}
	eventually(t, "released", func() bool { return r.h.Connections() == 0 })
	if r.src.count() != 0 {
		t.Fatalf("rejected requests touch no herdr: %d", r.src.count())
	}
}

func TestARevokedLeaseOrShutdownClosesTheStream(t *testing.T) {
	lease := make(chan struct{})
	r := newStreamRig(t, Options{Revoked: func(*http.Request) <-chan struct{} { return lease }})
	c := r.dial(t, "w1:p1", "")
	readText(t, c)
	close(lease)
	if !closedSoon(c) {
		t.Fatal("revoked lease must close")
	}
	eventually(t, "released", func() bool { return r.h.Connections() == 0 })
	late := r.dial(t, "w1:p1", "")
	if !closedSoon(late) {
		t.Fatal("an already revoked lease serves nothing")
	}

	s := newStreamRig(t, Options{})
	open := s.dial(t, "w1:p1", "")
	readText(t, open)
	s.bg.Stop()
	if !closedSoon(open) {
		t.Fatal("shutdown must close")
	}
	eventually(t, "released", func() bool { return s.h.Connections() == 0 })
}

func TestAnOversizedOrInvalidInboundMessageClosesTheStream(t *testing.T) {
	r := newStreamRig(t, Options{})
	for _, send := range []func(c *websocket.Conn){
		func(c *websocket.Conn) {
			_ = c.Write(ctxT(t), websocket.MessageBinary, make([]byte, MaxInboundBytes+1))
		},
		func(c *websocket.Conn) { _ = c.Write(ctxT(t), websocket.MessageText, []byte{0xff, 0xfe}) },
	} {
		eventually(t, "idle", func() bool { return r.h.Connections() == 0 })
		c := r.dial(t, "w1:p1", "")
		readText(t, c)
		send(c)
		go func() {
			for {
				if _, _, err := c.Read(context.Background()); err != nil {
					return
				}
			}
		}()
		eventually(t, "connection dropped", func() bool { return r.h.Connections() == 0 })
	}
}

func TestTheStreamUpgradesARawHTTP11Request(t *testing.T) {
	r := newStreamRig(t, Options{})
	ticket := r.mint(t, wsticket.Binding{Purpose: wsticket.PurposeShell, Host: "local", PaneID: "w1:p1"})
	conn, err := net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "GET /api/hosts/local/shells/w1%%3Ap1/stream?source=visible&format=ansi&ticket=%s HTTP/1.1\r\nHost: 127.0.0.1\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", ticket)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("要升級成 WebSocket: %d", resp.StatusCode)
	}
}

func TestARotatedUITokenClosesTheShellStream(t *testing.T) {
	token, path := fileToken(t)
	r := newStreamRig(t, Options{
		UIToken:           token,
		CheckSession:      func(context.Context) bool { return true },
		SessionCheckEvery: 5 * time.Millisecond,
	})
	c := r.dial(t, "w1:p1", "")
	readText(t, c)
	oldTicket := r.mint(t, wsticket.Binding{Purpose: wsticket.PurposeShell, Host: "local", PaneID: "w1:p1"})
	if err := os.WriteFile(path, []byte("rotated-token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !closedSoon(c) {
		t.Fatal("a rotated UI token must close the shell stream")
	}
	eventually(t, "released", func() bool { return r.h.Connections() == 0 })
	_, resp, err := websocket.Dial(ctxT(t), r.url+"/api/hosts/local/shells/w1:p1/stream?ticket="+oldTicket, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the old token ticket still opens a shell stream: %v", err)
	}
}
