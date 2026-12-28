package ws

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

type rig struct {
	h       *Handler
	bus     *eventbus.Bus
	bg      *appstate.Background
	tickets *wsticket.Store
	url     string
}

func newRig(t *testing.T, o Options) *rig {
	t.Helper()
	o.Bus = eventbus.NewBus()
	o.Background = appstate.NewBackground()
	if o.UIToken == nil {
		o.UIToken = auth.Fixed("test-token")
	}
	if o.Tickets == nil {
		o.Tickets = wsticket.New()
	}
	h, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		o.Background.Stop()
		if left := o.Background.WaitFor(5 * time.Second); left != nil {
			t.Errorf("tasks left running: %v", left)
		}
		srv.Close()
	})
	return &rig{h: h, bus: o.Bus, bg: o.Background, tickets: o.Tickets, url: srv.URL}
}

func (r *rig) mintWS(t *testing.T) string {
	t.Helper()
	tok, err := r.h.o.UIToken.Current()
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.tickets.Mint(wsticket.Binding{Purpose: wsticket.PurposeWS}, "user", "", tok)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func (r *rig) dial(t *testing.T, query string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(ctxT(t), r.url+"/ws?ticket="+r.mintWS(t)+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(-1)
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func (r *rig) emit(t *testing.T, mark string) {
	t.Helper()
	if err := r.bus.Emit(context.Background(), eventbus.KindBotChanged, map[string]any{"mark": mark}); err != nil {
		t.Fatal(err)
	}
}

type frame struct {
	Seq  uint64 `json:"seq"`
	Type string `json:"type"`
	Data struct {
		Mark string `json:"mark"`
	} `json:"data"`
}

func read(t *testing.T, conn *websocket.Conn) frame {
	t.Helper()
	_, raw, err := conn.Read(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	var f frame
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func TestRejectionsMatchRust(t *testing.T) {
	r := newRig(t, Options{})
	upgrade := map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="}
	cases := []struct {
		name, method, query string
		set                 map[string]string
		drop                string
		status              int
		body                string
	}{
		{"method", "POST", "token=test-token", nil, "", 405, "Request method must be `GET`"},
		{"connection", "GET", "token=test-token", nil, "Connection", 400, "Connection header did not include 'upgrade'"},
		{"upgrade", "GET", "token=test-token", nil, "Upgrade", 400, "`Upgrade` header did not include 'websocket'"},
		{"key", "GET", "token=test-token", nil, "Sec-WebSocket-Key", 400, "`Sec-WebSocket-Key` header missing"},
		{"version", "GET", "token=test-token", nil, "Sec-WebSocket-Version", 400, "`Sec-WebSocket-Version` header did not include '13'"},
		{"origin", "GET", "token=test-token", map[string]string{"Origin": "http://evil.example"}, "", 403, "bad origin"},
		{"lan origin while off", "GET", "token=test-token", map[string]string{"Origin": "http://box.local"}, "", 403, "bad origin"},
		{"bot header", "GET", "token=test-token", map[string]string{"X-AM-Bot-Id": ""}, "", 401, "mixed credentials"},
		{"service header", "GET", "token=test-token", map[string]string{"X-AM-Service-Token": "x"}, "", 401, "mixed credentials"},
		{"child header", "GET", "token=test-token", map[string]string{"X-AM-Child-Token": "x"}, "", 401, "mixed credentials"},
		{"no token", "GET", "", nil, "", 401, "bad token"},
		{"preview origin without token", "GET", "", map[string]string{"Origin": "http://127.0.0.1:7800"}, "", 401, "bad token"},
		{"header token only", "GET", "", map[string]string{"X-AM-Token": "test-token"}, "", 401, "bad token"},
		{"last token wins", "GET", "token=test-token&token=%zz", nil, "", 401, "bad token"},
	}
	for _, c := range cases {
		req, err := http.NewRequestWithContext(ctxT(t), c.method, r.url+"/ws?"+c.query, nil)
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
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != c.status || string(body) != c.body {
			t.Errorf("%s: %d %q, want %d %q", c.name, resp.StatusCode, body, c.status, c.body)
		}
	}
	if r.h.Connections() != 0 {
		t.Fatal("rejected requests hold no slot")
	}
}

func TestPingCarriesNoSeqAndEventsArriveBetweenPings(t *testing.T) {
	r := newRig(t, Options{PingEvery: 20 * time.Millisecond})
	conn := r.dial(t, "")
	for range 2 {
		_, raw, err := conn.Read(ctxT(t))
		if err != nil || string(raw) != `{"type":"ping"}` {
			t.Fatalf("%s %v", raw, err)
		}
	}
	if r.bus.CurrentSeq() != 0 {
		t.Fatal("ping must not take a seq")
	}
	r.emit(t, "x")
	f := read(t, conn)
	for f.Type == "ping" {
		f = read(t, conn)
	}
	if f.Data.Mark != "x" || f.Seq != 1 {
		t.Fatalf("%+v", f)
	}
}

func TestReconnectReplaysAfterSinceOrAsksForResync(t *testing.T) {
	r := newRig(t, Options{})
	for _, m := range []string{"a", "b", "c"} {
		r.emit(t, m)
	}
	conn := r.dial(t, "&since=1")
	if f, g := read(t, conn), read(t, conn); f.Data.Mark != "b" || g.Data.Mark != "c" {
		t.Fatalf("%+v %+v", f, g)
	}
	future := r.dial(t, "&since=99")
	if f := read(t, future); f.Type != "resync" || f.Seq != 3 {
		t.Fatalf("%+v", f)
	}
	for range eventbus.RingSize {
		r.emit(t, "fill")
	}
	gap := r.dial(t, "&since=1")
	if f := read(t, gap); f.Type != "resync" || f.Seq != r.bus.CurrentSeq() {
		t.Fatalf("%+v", f)
	}
	idle := r.bus.Listeners()
	for _, query := range []string{"", "&since=abc", "&since=-1"} {
		fresh := r.dial(t, query)
		eventually(t, "subscribed", func() bool { return r.bus.Listeners() == idle+1 })
		r.emit(t, "live"+query)
		if f := read(t, fresh); f.Data.Mark != "live"+query {
			t.Fatalf("%q must not replay: %+v", query, f)
		}
		_ = fresh.CloseNow()
		eventually(t, "unsubscribed", func() bool { return r.bus.Listeners() == idle })
	}
}

func TestEventBetweenSubscribeAndBacklogIsSentOnce(t *testing.T) {
	r := newRig(t, Options{})
	r.emit(t, "before")
	r.h.subscribed = func() { r.emit(t, "in_window") }
	conn := r.dial(t, "&since=1")
	first := read(t, conn)
	r.emit(t, "sentinel")
	second := read(t, conn)
	if first.Data.Mark != "in_window" || second.Data.Mark != "sentinel" || second.Seq <= first.Seq {
		t.Fatalf("%+v %+v", first, second)
	}
}

func TestSlowConnectionGetsResyncThenTheKeptTail(t *testing.T) {
	r := newRig(t, Options{})
	r.h.subscribed = func() {
		for range eventbus.Capacity + 3 {
			r.emit(t, "flood")
		}
	}
	conn := r.dial(t, "")
	if f := read(t, conn); f.Type != "resync" || f.Seq != eventbus.Capacity+3 {
		t.Fatalf("%+v", f)
	}
	if f := read(t, conn); f.Seq != 4 {
		t.Fatalf("%+v", f)
	}
}

func TestEverySubscriberGetsEveryEvent(t *testing.T) {
	r := newRig(t, Options{})
	conns := []*websocket.Conn{r.dial(t, ""), r.dial(t, ""), r.dial(t, "")}
	eventually(t, "all subscribed", func() bool { return r.bus.Listeners() == 3 })
	r.emit(t, "all")
	for _, c := range conns {
		if f := read(t, c); f.Data.Mark != "all" {
			t.Fatalf("%+v", f)
		}
	}
}

func TestConnectionCapReleasesSlots(t *testing.T) {
	r := newRig(t, Options{MaxConnections: 2})
	first := r.dial(t, "")
	r.dial(t, "")
	_, resp, err := websocket.Dial(ctxT(t), r.url+"/ws?ticket="+r.mintWS(t), nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("third connection: %v", err)
	}
	_ = first.CloseNow()
	eventually(t, "slot released", func() bool { return r.h.Connections() == 1 })
	r.dial(t, "")
}

func TestInboundLimitAndInvalidTextCloseTheConnection(t *testing.T) {
	r := newRig(t, Options{})
	ok := r.dial(t, "")
	if err := ok.Write(ctxT(t), websocket.MessageBinary, make([]byte, MaxInboundBytes)); err != nil {
		t.Fatal(err)
	}
	if err := ok.Write(ctxT(t), websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "subscribed", func() bool { return r.bus.Listeners() == 1 })
	r.emit(t, "still here")
	if f := read(t, ok); f.Data.Mark != "still here" {
		t.Fatalf("%+v", f)
	}
	_ = ok.CloseNow()
	for _, send := range []func(c *websocket.Conn){
		func(c *websocket.Conn) {
			_ = c.Write(ctxT(t), websocket.MessageBinary, make([]byte, MaxInboundBytes+1))
		},
		func(c *websocket.Conn) { _ = c.Write(ctxT(t), websocket.MessageText, []byte{0xff, 0xfe}) },
	} {
		eventually(t, "idle", func() bool { return r.h.Connections() == 0 })
		c := r.dial(t, "")
		send(c)
		go func() { _, _, _ = c.Read(context.Background()) }()
		eventually(t, "connection dropped", func() bool { return r.h.Connections() == 0 })
	}
}

func TestAClientThatNeverReadsIsDropped(t *testing.T) {
	r := newRig(t, Options{SendTimeout: 200 * time.Millisecond})
	r.dial(t, "")
	eventually(t, "subscribed", func() bool { return r.bus.Listeners() == 1 })
	big := strings.Repeat("x", 1<<20)
	for range 32 {
		r.emit(t, big)
	}
	eventually(t, "stuck connection dropped", func() bool { return r.h.Connections() == 0 && r.bus.Listeners() == 0 })
}

func TestRevokedLeaseAndShutdownCloseTheConnection(t *testing.T) {
	lease := make(chan struct{})
	r := newRig(t, Options{Revoked: func(*http.Request) <-chan struct{} { return lease }})
	c := r.dial(t, "")
	eventually(t, "subscribed", func() bool { return r.bus.Listeners() == 1 })
	close(lease)
	if _, _, err := c.Read(ctxT(t)); err == nil {
		t.Fatal("revoked lease must close")
	}
	eventually(t, "released", func() bool { return r.h.Connections() == 0 })
	late := r.dial(t, "")
	if _, _, err := late.Read(ctxT(t)); err == nil {
		t.Fatal("an already revoked lease serves nothing")
	}

	s := newRig(t, Options{})
	open := s.dial(t, "")
	eventually(t, "subscribed", func() bool { return s.bus.Listeners() == 1 })
	s.bg.Stop()
	if _, _, err := open.Read(ctxT(t)); err == nil {
		t.Fatal("shutdown must close")
	}
	eventually(t, "released", func() bool { return s.h.Connections() == 0 })
}

func TestOnlyMessageAddedIsDecorated(t *testing.T) {
	r := newRig(t, Options{Decorate: func(_ context.Context, data map[string]any) {
		data["message"].(map[string]any)["relay_from_name"] = "amy"
	}})
	conn := r.dial(t, "")
	eventually(t, "subscribed", func() bool { return r.bus.Listeners() == 1 })
	_ = r.bus.Emit(context.Background(), eventbus.KindMessageAdded, map[string]any{"message": map[string]any{"id": "m"}})
	_, raw, err := conn.Read(ctxT(t))
	want := `{"data":{"message":{"id":"m","relay_from_name":"amy"}},"seq":1,"type":"message_added"}`
	if err != nil || string(raw) != want {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestLANWithoutRevocationRefusesToAssemble(t *testing.T) {
	revoked := func(*http.Request) <-chan struct{} { return nil }
	for _, lan := range []bool{true, false} {
		allow := func() bool { return lan }
		if h, err := New(Options{AllowLAN: allow}); err == nil || h != nil {
			t.Fatalf("lan=%v assembled without revocation", lan)
		}
		if _, err := New(Options{AllowLAN: allow, Revoked: revoked}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := New(Options{}); err != nil {
		t.Fatal("loopback only needs no revocation:", err)
	}
}

func TestARotatedUITokenStopsOpeningConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-token")
	if err := os.WriteFile(path, []byte("test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := auth.NewFileToken(path)
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, Options{UIToken: token})
	r.dial(t, "")
	oldTicket := r.mintWS(t)
	if err := os.WriteFile(path, []byte("rotated-token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, resp, err := websocket.Dial(ctxT(t), r.url+"/ws?ticket="+oldTicket, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old token ticket still opens a connection: %v", err)
	}
}
