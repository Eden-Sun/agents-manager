package aitext

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/voice"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

type callBots struct {
	mu   sync.Mutex
	line string
	text string
}

func (b *callBots) Bot(context.Context, string) (voicecall.Bot, error) {
	return voicecall.Bot{Supported: true, RunID: "r", Running: true}, nil
}
func (b *callBots) Process(context.Context, string, string) (voicecall.Process, error) {
	return voicecall.Process{PID: 1, Audio: true}, nil
}
func (b *callBots) Lock(context.Context, string) (func(), error)             { return func() {}, nil }
func (b *callBots) Composer(context.Context, string, string) (string, error) { return "empty", nil }
func (b *callBots) Screen(context.Context, string, string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return "❯ " + b.text + "\n" + b.line + "\n", nil
}
func (b *callBots) SendText(_ context.Context, _, _, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.text = text
	return nil
}
func (b *callBots) SendKeys(_ context.Context, _, _ string, keys ...string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.text, b.line = "", ""
	if keys[0] == "Enter" {
		b.line = "✔ Call · listening · ctrl+x h to hang up"
	}
	return nil
}

type callDevice struct {
	done chan struct{}
	once sync.Once
}

func (d *callDevice) Ready(string) bool { return true }
func (d *callDevice) Open(context.Context, voicecall.Owner, int) (voicecall.Device, error) {
	return &callDevice{done: make(chan struct{})}, nil
}
func (d *callDevice) WriteMic([]byte) error { return nil }
func (d *callDevice) ReadSpeaker(f []byte) error {
	select {
	case <-d.done:
		return errors.New("closed")
	case <-time.After(20 * time.Millisecond):
		f[0] = 9
		return nil
	}
}
func (d *callDevice) InUse(context.Context) (bool, error) { return true, nil }
func (d *callDevice) Done() <-chan struct{}               { return d.done }
func (d *callDevice) Close()                              { d.once.Do(func() { close(d.done) }) }

type callRig struct {
	t     *testing.T
	srv   *httptest.Server
	store *wsticket.Store
}

func newCallRig(t *testing.T) *callRig {
	t.Helper()
	store := wsticket.New()
	depstest.Live(t, deps.Deps{UIToken: auth.Fixed("tok"), WSTickets: store})
	timing := voicecall.DefaultTiming()
	timing.Poll, timing.Settle, timing.Rejoin, timing.Hold, timing.Reconnect = 10*time.Millisecond, time.Millisecond, 2*time.Second, 2*time.Second, 300*time.Millisecond
	calls := &voicecall.Service{Bots: &callBots{}, Audio: &callDevice{}, NewID: func() string { return "call-1" }, Timing: timing}
	if err := Configure(Runtime{Translate: &msgtranslate.Service{}, Voice: &voice.Service{}, Calls: calls}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/bots/{id}/voice/call", voiceCall)
	mux.HandleFunc("GET /api/bots/{id}/voice/call/{call_id}", getVoiceCallHold)
	mux.HandleFunc("POST /api/bots/{id}/voice/call/{call_id}/hangup", func(w http.ResponseWriter, r *http.Request) {
		postVoiceCallHangup(current.Load(), true, w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { calls.Shutdown(3 * time.Second); srv.Close(); Reset() })
	return &callRig{t, srv, store}
}

func (r *callRig) ticket(p wsticket.Purpose, bot string) string {
	r.t.Helper()
	id, err := r.store.Mint(wsticket.Binding{Purpose: p, BotID: bot}, "user", "", "tok")
	if err != nil {
		r.t.Fatal(err)
	}
	return "ticket=" + id
}

func (r *callRig) dial(query string, h http.Header) (*websocket.Conn, int) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(r.srv.URL, "http")+"/api/bots/b1/voice/call?"+query, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		if resp == nil {
			r.t.Fatal(err)
		}
		return nil, resp.StatusCode
	}
	r.t.Cleanup(func() { _ = conn.CloseNow() })
	return conn, 101
}

func (r *callRig) open(first string) *websocket.Conn {
	r.t.Helper()
	conn, code := r.dial(r.ticket(wsticket.PurposeCall, "b1"), nil)
	if conn == nil {
		r.t.Fatalf("refused with %d", code)
	}
	r.send(conn, websocket.MessageText, []byte(first))
	return conn
}

func (r *callRig) send(conn *websocket.Conn, typ websocket.MessageType, data []byte) {
	r.t.Helper()
	if err := conn.Write(context.Background(), typ, data); err != nil {
		r.t.Fatal(err)
	}
}

func (r *callRig) until(conn *websocket.Conn, ok func(m map[string]any, audio []byte) bool) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			r.t.Fatal(err)
		}
		if typ == websocket.MessageBinary {
			if ok(nil, data) {
				return
			}
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			r.t.Fatal(err)
		}
		if ok(m, nil) {
			return
		}
	}
}

func (r *callRig) ended(conn *websocket.Conn, reason string) {
	r.t.Helper()
	r.until(conn, func(m map[string]any, _ []byte) bool {
		if m["type"] != "ended" {
			return false
		}
		if m["reason"] != reason {
			r.t.Fatalf("ended with %v, want %s", m, reason)
		}
		return true
	})
}

func isListening(m map[string]any, _ []byte) bool {
	return m["state"] == "listening" && m["call_id"] == "call-1"
}

func TestVoiceCallTakesOnlyTheUsersOwnTicket(t *testing.T) {
	r := newCallRig(t)
	good := func() string { return r.ticket(wsticket.PurposeCall, "b1") }
	for name, c := range map[string]struct {
		query string
		h     http.Header
	}{
		"nothing":               {"", nil},
		"the UI token":          {"token=tok", nil},
		"a transcription entry": {r.ticket(wsticket.PurposeVoice, "b1"), nil},
		"another bot's ticket":  {r.ticket(wsticket.PurposeCall, "b2"), nil},
		"a bot":                 {good(), http.Header{"X-Am-Bot-Id": {"b1"}, "X-Am-Bot-Token": {"x"}}},
		"another site":          {good(), http.Header{"Origin": {"https://evil.example"}}},
	} {
		if _, code := r.dial(c.query, c.h); code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, code)
		}
	}
	once := good()
	if conn, _ := r.dial(once, nil); conn == nil {
		t.Fatal("a good ticket was refused")
	}
	if _, code := r.dial(once, nil); code != http.StatusUnauthorized {
		t.Fatal("a ticket worked twice")
	}
}

func TestVoiceCallSession(t *testing.T) {
	r := newCallRig(t)
	conn := r.open(`{"type":"start"}`)
	r.until(conn, isListening)
	r.until(conn, func(_ map[string]any, a []byte) bool { return len(a) == voicecall.FrameBytes && a[0] == 9 })
	busy := r.open(`{"type":"start"}`)
	r.ended(busy, voicecall.RefuseBusy)
	r.send(conn, websocket.MessageBinary, make([]byte, voicecall.FrameBytes))
	r.send(conn, websocket.MessageText, []byte(`{"type":"mute","on":true}`))
	r.until(conn, func(m map[string]any, _ []byte) bool { return m["muted"] == true })
	_ = conn.CloseNow()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(r.srv.URL + "/api/bots/b1/voice/call/call-1")
		if err != nil {
			r.t.Fatal(err)
		}
		var st struct {
			Held bool `json:"held"`
		}
		err = json.NewDecoder(resp.Body).Decode(&st)
		resp.Body.Close()
		if err != nil {
			r.t.Fatal(err)
		}
		if st.Held {
			break
		}
		if time.Now().After(deadline) {
			r.t.Fatal("the server never detached the closed connection")
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.ended(r.open(`{"type":"resume","call_id":"other"}`), voicecall.RefuseGone)
	conn = r.open(`{"type":"resume","call_id":"call-1"}`)
	r.until(conn, func(m map[string]any, a []byte) bool { return isListening(m, a) && m["muted"] == true })
	r.send(conn, websocket.MessageText, []byte(`{"type":"hangup"}`))
	r.ended(conn, voicecall.EndHangup)
}

func TestVoiceCallEndsOnAnythingUnexpected(t *testing.T) {
	r := newCallRig(t)
	r.ended(r.open(`{"type":"hangup"}`), voicecall.EndBadMessage)
	r.ended(r.open(`nope`), voicecall.EndBadMessage)
	for name, c := range map[string]struct {
		typ  websocket.MessageType
		data []byte
		n    int
		want string
	}{
		"short frame":  {websocket.MessageBinary, make([]byte, 10), 1, voicecall.EndBadAudio},
		"flood":        {websocket.MessageBinary, make([]byte, voicecall.FrameBytes), 1200, voicecall.EndBadAudio},
		"unknown text": {websocket.MessageText, []byte(`{"type":"keys","keys":"Enter"}`), 1, voicecall.EndBadMessage},
		"long text":    {websocket.MessageText, []byte(`{"type":"mute","on":true,"x":"` + strings.Repeat("a", 2000) + `"}`), 1, voicecall.EndBadMessage},
	} {
		conn := r.open(`{"type":"start"}`)
		r.until(conn, isListening)
		for range c.n {
			if conn.Write(context.Background(), c.typ, c.data) != nil {
				break
			}
		}
		t.Log(name)
		r.ended(conn, c.want)
	}
}

func TestTheOpeningLinesSoundIsMarkedOnTheSocket(t *testing.T) {
	r := newCallRig(t)
	line := make([]byte, voicecall.FrameBytes)
	line[0], line[2], line[3] = 1, 0x88, 0x13
	current.Load().Calls.(*voicecall.Service).Greeting = func() [][]byte { return [][]byte{line, line, line} }
	conn := r.open(`{"type":"start"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var seen []string
	for len(seen) == 0 || seen[len(seen)-1] != "other" || !slices.Contains(seen, "line_end") {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err, seen)
		}
		what := ""
		switch {
		case typ == websocket.MessageBinary && data[0] == 1:
			what = "line"
		case typ == websocket.MessageBinary:
			what = "other"
		case strings.Contains(string(data), "line_start"):
			what = "line_start"
		case strings.Contains(string(data), "line_end"):
			what = "line_end"
		default:
			continue
		}
		if len(seen) == 0 || seen[len(seen)-1] != what {
			seen = append(seen, what)
		}
	}
	if i := slices.Index(seen, "line_start"); i < 0 || !slices.Equal(seen[i:], []string{"line_start", "line", "line_end", "other"}) {
		t.Fatal(seen)
	}
}

func TestAHeartbeatsPlayedValueNeverEndsTheCall(t *testing.T) {
	r := newCallRig(t)
	conn := r.open(`{"type":"start"}`)
	for _, v := range []string{`1200`, `-1`, `1.5`, `1e9`, `"soon"`, `null`, `{}`, `99999999999999999999`} {
		r.send(conn, websocket.MessageText, []byte(`{"type":"heartbeat","played_ms":`+v+`}`))
	}
	r.send(conn, websocket.MessageText, []byte(`{"type":"hangup"}`))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if typ == websocket.MessageText && strings.Contains(string(data), `"ended"`) {
			if !strings.Contains(string(data), `"hangup"`) {
				t.Fatal(string(data))
			}
			return
		}
	}
}
