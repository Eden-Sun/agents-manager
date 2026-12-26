package aitext

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
	return voicecall.Bot{RunID: "r", Running: true}, nil
}
func (b *callBots) Lock(context.Context, string) (func(), error)             { return func() {}, nil }
func (b *callBots) Composer(context.Context, string, string) (string, error) { return "empty", nil }
func (b *callBots) Screen(context.Context, string, string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return "❯ " + b.text + "\n⏸ manual mode on\n" + b.line + "\n", nil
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

func (d *callDevice) Ready() bool { return true }
func (d *callDevice) Open(context.Context, voicecall.Owner) (voicecall.Device, error) {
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

type callPhone struct{}

func (callPhone) Enter(_ context.Context, _ string, jobs uint32) (string, *voicecall.Refusal) {
	if jobs == 7 {
		return "", &voicecall.Refusal{Reason: voicecall.RefuseBackgroundJobs, Detail: "8"}
	}
	return "r", nil
}
func (callPhone) Exit(string) {}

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
	timing.Poll, timing.Settle, timing.Rejoin = 10*time.Millisecond, time.Millisecond, 2*time.Second
	calls := &voicecall.Service{Bots: &callBots{}, Phone: callPhone{}, Audio: &callDevice{}, NewID: func() string { return "call-1" }, Timing: timing}
	if err := Configure(Runtime{Translate: &msgtranslate.Service{}, Voice: &voice.Service{}, Calls: calls}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/bots/{id}/voice/call", voiceCall)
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
	r.ended(r.open(`{"type":"start","stop_background_jobs":-1}`), voicecall.EndBadMessage)
	r.ended(r.open(`{"type":"start","stop_background_jobs":true}`), voicecall.EndBadMessage)
	r.ended(r.open(`{"type":"start","stop_background_jobs":7}`), voicecall.RefuseBackgroundJobs)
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
