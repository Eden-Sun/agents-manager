package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/proxy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/server"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const liveWSTestToken = "fixture-ui"

type liveWSTestGate struct {
	enabled atomic.Bool
}

func (g *liveWSTestGate) Enter(context.Context) (func(), bool) {
	return func() {}, g.enabled.Load()
}

type livePushTest struct {
	c         *core
	srv       *httptest.Server
	dir       string
	tokenPath string
	gate      *liveWSTestGate
	fallback  *atomic.Int32
}

func newLivePushTest(t *testing.T) *livePushTest {
	t.Helper()
	c := b1Core(t).c
	dir := filepath.Join(c.shadowRoot, c.shadowWork)
	tokenPath := filepath.Join(t.TempDir(), "ui-token")
	if err := os.WriteFile(tokenPath, []byte(liveWSTestToken), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := auth.NewFileToken(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	gate := &liveWSTestGate{}
	gate.enabled.Store(true)
	var fallback atomic.Int32
	notReady := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fallback.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	deps.Configure(deps.Deps{DB: c.conn, DataDir: dir, UIToken: token, Upstream: notReady, Gate: gate, Standalone: true})
	t.Setenv(deps.ReadRoutesEnv, "")
	t.Setenv(deps.P2GroupsEnv, "")
	c.rt.Mode = ports.ModeLive
	if err := wireEventBus(c); err != nil {
		t.Fatal(err)
	}
	c.events.ws = nil
	if err := wireEvents(c); err != nil {
		t.Fatal(err)
	}
	c.publishWS()
	srv := httptest.NewServer(deps.MarkServed(server.Standalone(fstest.MapFS{}, notReady, func(*http.Request) bool { return true })))
	t.Cleanup(func() {
		c.state.Stop()
		if left := c.state.Background.WaitFor(3 * time.Second); len(left) != 0 {
			t.Errorf("live WS tasks left: %v", left)
		}
		srv.Close()
		liveWS.Store(nil)
		deps.SetEmitter(nil)
		deps.Reset()
	})
	return &livePushTest{c: c, srv: srv, dir: dir, tokenPath: tokenPath, gate: gate, fallback: &fallback}
}

func (f *livePushTest) dial(t *testing.T, since uint64) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	q := url.Values{"token": {liveWSTestToken}, "since": {fmt.Sprint(since)}}
	conn, resp, err := websocket.Dial(ctx, f.srv.URL+"/ws?"+q.Encode(), nil)
	if err != nil {
		t.Fatalf("live WebSocket handshake: %v", err)
	}
	if resp.Header.Get(deps.ServedByHeader) != "go" {
		t.Error("upgrade was not served by Go")
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func (f *livePushTest) emit(t *testing.T, kind string, n int) uint64 {
	t.Helper()
	seq, err := f.c.rt.EventSink.Emit(t.Context(), ports.EventEnvelope{Kind: kind, PayloadJSON: fmt.Sprintf(`{"n":%d}`, n)})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

type livePushFrame struct {
	Type string  `json:"type"`
	Seq  *uint64 `json:"seq"`
	Data struct {
		N int `json:"n"`
	} `json:"data"`
}

func readLivePush(t *testing.T, c *websocket.Conn, timeout time.Duration) livePushFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	kind, raw, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got livePushFrame
	if err := json.Unmarshal(raw, &got); err != nil || kind != websocket.MessageText {
		t.Fatalf("frame %q: %v", raw, err)
	}
	return got
}

func wantLivePush(t *testing.T, c *websocket.Conn, kind string, seq uint64, n int) {
	t.Helper()
	got := readLivePush(t, c, 4*time.Second)
	if got.Type != kind || got.Seq == nil || *got.Seq != seq || got.Data.N != n {
		t.Fatalf("frame = %+v, want %s seq %d n %d", got, kind, seq, n)
	}
}

func requireLivePushClosed(t *testing.T, c *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, raw, err := c.Read(ctx)
	if err == nil || ctx.Err() != nil {
		t.Fatalf("want server disconnect, got frame %q, read error %v, context %v", raw, err, ctx.Err())
	}
}

func TestLiveWSClientsReadStateAndReceiveOrderedEventsAndReplay(t *testing.T) {
	f := newLivePushTest(t)
	first := f.emit(t, eventbus.KindProjectChanged, 1)
	one, two := f.dial(t, first-1), f.dial(t, first-1)
	for _, client := range []*websocket.Conn{one, two} {
		wantLivePush(t, client, eventbus.KindProjectChanged, first, 1)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.srv.URL+"/api/state", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-AM-Token", liveWSTestToken)
		resp, err := f.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var snapshot struct {
			Seq      uint64 `json:"daemon_seq"`
			Projects []struct{ Bots []struct{ ID string } }
		}
		err = json.NewDecoder(resp.Body).Decode(&snapshot)
		resp.Body.Close()
		found := false
		for _, p := range snapshot.Projects {
			for _, b := range p.Bots {
				found = found || b.ID == "b7-b"
			}
		}
		if err != nil || resp.StatusCode != http.StatusOK || !found || snapshot.Seq != first {
			t.Fatalf("initial snapshot: HTTP %d, bots present %v, seq %d (%v)", resp.StatusCode, found, snapshot.Seq, err)
		}
	}
	deps.EmitAfterCommit(eventbus.KindProjectChanged, map[string]any{"n": 2})()
	third := f.emit(t, eventbus.KindProjectChanged, 3)
	for _, client := range []*websocket.Conn{one, two} {
		wantLivePush(t, client, eventbus.KindProjectChanged, first+1, 2)
		wantLivePush(t, client, eventbus.KindProjectChanged, third, 3)
	}
	_ = two.CloseNow()
	two = f.dial(t, first+1)
	wantLivePush(t, two, eventbus.KindProjectChanged, third, 3)
	for _, client := range []*websocket.Conn{one, two} {
		if ping := readLivePush(t, client, 25*time.Second); ping.Type != "ping" || ping.Seq != nil {
			t.Fatalf("heartbeat = %+v", ping)
		}
	}
	f.c.state.Stop()
	requireLivePushClosed(t, one)
	requireLivePushClosed(t, two)
	if got := f.fallback.Load(); got != 0 {
		t.Fatalf("%d live requests went upstream", got)
	}
}

func TestLiveWSDisconnectsBothClientsWhenTheSessionChanges(t *testing.T) {
	cases := []struct {
		name       string
		invalidate func(*testing.T, *livePushTest)
		withEvent  bool
	}{
		{"db_gate", func(_ *testing.T, f *livePushTest) { f.gate.enabled.Store(false) }, false},
		{"startup_gate", func(_ *testing.T, f *livePushTest) { f.c.state.Startup.SetReady(false) }, true},
		{"token", func(t *testing.T, f *livePushTest) {
			if err := os.Remove(f.tokenPath); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"db_file", func(t *testing.T, f *livePushTest) {
			replacement, _ := testdb.Fresh(t, "")
			if err := os.Rename(db.Path(replacement), db.Path(f.dir)); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"db_pool", func(t *testing.T, f *livePushTest) {
			_, replacement := testdb.Fresh(t, "")
			deps.FollowPool(f.gate, replacement)
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLivePushTest(t)
			seq := f.emit(t, eventbus.KindProjectChanged, 1)
			one, two := f.dial(t, seq-1), f.dial(t, seq-1)
			wantLivePush(t, one, eventbus.KindProjectChanged, seq, 1)
			wantLivePush(t, two, eventbus.KindProjectChanged, seq, 1)
			tc.invalidate(t, f)
			if tc.withEvent {
				f.emit(t, eventbus.KindProjectChanged, 2)
			}
			requireLivePushClosed(t, one)
			requireLivePushClosed(t, two)
			if tc.name == "db_file" || tc.name == "db_pool" {
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
				defer cancel()
				conn, resp, err := websocket.Dial(ctx, f.srv.URL+"/ws?token="+liveWSTestToken, nil)
				if conn != nil {
					conn.CloseNow()
				}
				if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
					t.Fatal("old event bus accepted a new connection for the replacement database")
				}
			}
			if got := f.fallback.Load(); got != 0 {
				t.Fatalf("%d upgraded requests went upstream", got)
			}
		})
	}
}

func TestFrontDoorWSStillForwardsTheUpgradeToItsUpstream(t *testing.T) {
	var forwarded atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded.Add(1)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		_ = c.Write(t.Context(), websocket.MessageText, []byte(`{"type":"rust-fixture"}`))
	}))
	t.Cleanup(upstream.Close)
	up, err := proxy.New(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	up = deps.Forwarded(up)
	deps.Configure(deps.Deps{Upstream: up})
	t.Cleanup(deps.Reset)
	liveWS.Store(nil)
	t.Setenv(deps.ReadRoutesEnv, "/ws")
	srv := httptest.NewServer(buildHandler(fstest.MapFS{}, up, func(*http.Request) bool { return false }, func() access.State { return access.Disabled }))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, srv.URL+"/ws?token="+liveWSTestToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if resp.Header.Get(deps.ServedByHeader) != "" || readLivePush(t, conn, 4*time.Second).Type != "rust-fixture" || forwarded.Load() != 1 {
		t.Fatalf("front door failed to forward the single upgrade: count %d", forwarded.Load())
	}
}

type wsPausingListener struct {
	net.Listener
	first            sync.Once
	armed            atomic.Bool
	blocked, release chan struct{}
}

func (l *wsPausingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.first.Do(func() { c = &wsPausingConn{Conn: c, listener: l} })
	return c, nil
}

type wsPausingConn struct {
	net.Conn
	listener *wsPausingListener
}

func (c *wsPausingConn) Write(p []byte) (int, error) {
	l := c.listener
	if l.armed.CompareAndSwap(true, false) {
		close(l.blocked)
		<-l.release
	}
	return c.Conn.Write(p)
}

func TestLiveWSSlowClientResyncDoesNotDelayTheOtherClient(t *testing.T) {
	f := newLivePushTest(t)
	srv := httptest.NewUnstartedServer(f.srv.Config.Handler)
	listener := &wsPausingListener{Listener: srv.Listener, blocked: make(chan struct{}), release: make(chan struct{})}
	srv.Listener = listener
	srv.Start()
	var release sync.Once
	unpause := func() { release.Do(func() { close(listener.release) }) }
	t.Cleanup(func() { unpause(); srv.Close() })
	f.srv = srv
	first := f.emit(t, eventbus.KindProjectChanged, 1)
	slow, fast := f.dial(t, first-1), f.dial(t, first-1)
	wantLivePush(t, slow, eventbus.KindProjectChanged, first, 1)
	wantLivePush(t, fast, eventbus.KindProjectChanged, first, 1)
	listener.armed.Store(true)
	blockedSeq := f.emit(t, eventbus.KindProjectChanged, 2)
	wait, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	select {
	case <-listener.blocked:
	case <-wait.Done():
		t.Fatal("the slow client did not reach its blocked write")
	}
	wantLivePush(t, fast, eventbus.KindProjectChanged, blockedSeq, 2)
	for i := 0; i <= eventbus.Capacity; i++ {
		seq := f.emit(t, eventbus.KindProjectChanged, i+3)
		wantLivePush(t, fast, eventbus.KindProjectChanged, seq, i+3)
	}
	unpause()
	wantLivePush(t, slow, eventbus.KindProjectChanged, blockedSeq, 2)
	if resync := readLivePush(t, slow, 4*time.Second); resync.Type != "resync" || resync.Seq == nil || *resync.Seq != f.c.bus.CurrentSeq() {
		t.Fatalf("slow client resync = %+v", resync)
	}
}

func TestShadowWSBringsUpItsOwnBusWithoutOutboundCalls(t *testing.T) {
	c := shadowCore(t, func(opts *options) { opts.serveAPI = true })
	t.Cleanup(func() { c.shutdown(nil) })
	srv := httptest.NewServer(shadowHandler(fstest.MapFS{}, c.state.Startup.IsReady))
	t.Cleanup(srv.Close)
	token, err := deps.Current().UIToken.Current()
	if err != nil {
		t.Fatal(err)
	}
	seq, err := c.rt.EventSink.Emit(t.Context(), ports.EventEnvelope{Kind: eventbus.KindProjectChanged, PayloadJSON: `{"n":1}`})
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"token": {token}, "since": {fmt.Sprint(seq - 1)}}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, srv.URL+"/ws?"+q.Encode(), nil)
	if err != nil {
		t.Fatal("shadow upgrade failed")
	}
	defer conn.CloseNow()
	wantLivePush(t, conn, eventbus.KindProjectChanged, seq, 1)
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("shadow attempted %d outbound calls", n)
	}
}
