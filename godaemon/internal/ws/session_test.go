package ws

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

func closed(t *testing.T, conns ...*websocket.Conn) {
	t.Helper()
	for _, c := range conns {
		for {
			if _, _, err := c.Read(ctxT(t)); err != nil {
				break
			}
		}
	}
}

func fileToken(t *testing.T) (auth.Token, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ui-token")
	if err := os.WriteFile(path, []byte("test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := auth.NewFileToken(path)
	if err != nil {
		t.Fatal(err)
	}
	return token, path
}

func TestAFailedSessionCheckClosesEveryConnection(t *testing.T) {
	var gone atomic.Bool
	r := newRig(t, Options{
		CheckSession:      func(context.Context) bool { return !gone.Load() },
		SessionCheckEvery: 5 * time.Millisecond,
	})
	conns := []*websocket.Conn{r.dial(t, ""), r.dial(t, ""), r.dial(t, "")}
	eventually(t, "subscribed", func() bool { return r.bus.Listeners() == 3 })
	r.emit(t, "before")
	for _, c := range conns {
		if f := read(t, c); f.Data.Mark != "before" {
			t.Fatalf("frame before the session ended: %+v", f)
		}
	}
	gone.Store(true)
	closed(t, conns...)
	eventually(t, "released", func() bool { return r.h.Connections() == 0 && r.bus.Listeners() == 0 })
	_, resp, err := websocket.Dial(ctxT(t), r.url+"/ws?token=test-token", nil)
	if err == nil || resp == nil || resp.StatusCode != 503 {
		t.Fatalf("a dead session still opens a connection: %v", err)
	}
}

func TestARotatedUITokenClosesEveryLiveConnection(t *testing.T) {
	token, path := fileToken(t)
	r := newRig(t, Options{
		UIToken:           token,
		CheckSession:      func(context.Context) bool { return true },
		SessionCheckEvery: 5 * time.Millisecond,
	})
	conns := []*websocket.Conn{r.dial(t, ""), r.dial(t, "")}
	eventually(t, "subscribed", func() bool { return r.bus.Listeners() == 2 })
	if err := os.WriteFile(path, []byte("rotated-token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	closed(t, conns...)
	eventually(t, "released", func() bool { return r.h.Connections() == 0 })

	fresh, _, err := websocket.Dial(ctxT(t), r.url+"/ws?token=rotated-token-value", nil)
	if err != nil {
		t.Fatalf("the new token must open a connection: %v", err)
	}
	t.Cleanup(func() { _ = fresh.CloseNow() })
	eventually(t, "subscribed again", func() bool { return r.bus.Listeners() == 1 })
	r.emit(t, "after")
	if f := read(t, fresh); f.Data.Mark != "after" {
		t.Fatalf("frame on the new token: %+v", f)
	}
}

func TestOneWatcherServesEveryConnectionAndAnEventIsCheckedOnce(t *testing.T) {
	var checks atomic.Int64
	r := newRig(t, Options{
		CheckSession:      func(context.Context) bool { checks.Add(1); return true },
		SessionCheckEvery: time.Hour,
	})
	conns := []*websocket.Conn{r.dial(t, ""), r.dial(t, ""), r.dial(t, ""), r.dial(t, "")}
	eventually(t, "subscribed", func() bool { return r.bus.Listeners() == 4 })
	sharing := func() int {
		r.h.sessions.mu.Lock()
		defer r.h.sessions.mu.Unlock()
		if r.h.sessions.current == nil {
			return 0
		}
		return r.h.sessions.current.refs
	}
	eventually(t, "all four connections share one watcher", func() bool { return sharing() == 4 })
	accepted := checks.Load()
	if accepted != 4 {
		t.Fatalf("session checked %d times while accepting 4 connections", accepted)
	}
	const events = 20
	for i := 0; i < events; i++ {
		r.emit(t, "tick")
		for _, c := range conns {
			read(t, c)
		}
	}
	if got := checks.Load() - accepted; got != events {
		t.Fatalf("session checked %d times for %d events sent to 4 connections: want once per event", got, events)
	}
	for _, c := range conns {
		_ = c.CloseNow()
	}
	eventually(t, "watcher stops with the last connection", func() bool { return r.h.Connections() == 0 && sharing() == 0 })
	r.dial(t, "")
	eventually(t, "a later connection starts a new watcher", func() bool { return sharing() == 1 })
}

func TestNoFrameIsSentOnceTheSessionIsGone(t *testing.T) {
	var gone atomic.Bool
	r := newRig(t, Options{
		CheckSession:      func(context.Context) bool { return !gone.Load() },
		SessionCheckEvery: time.Hour,
	})
	conns := []*websocket.Conn{r.dial(t, ""), r.dial(t, "")}
	eventually(t, "subscribed", func() bool { return r.bus.Listeners() == 2 })
	r.emit(t, "before")
	for _, c := range conns {
		read(t, c)
	}
	gone.Store(true)
	r.emit(t, "after")
	for _, c := range conns {
		if _, raw, err := c.Read(ctxT(t)); err == nil {
			t.Fatalf("a frame was sent after the session ended: %s", raw)
		}
	}
	eventually(t, "released", func() bool { return r.h.Connections() == 0 })
}

func TestAConnectionThatIsClosingDoesNotEndTheSharedSession(t *testing.T) {
	r := newRig(t, Options{
		CheckSession:      func(ctx context.Context) bool { return ctx.Err() == nil },
		SessionCheckEvery: time.Hour,
	})
	w, leave := r.h.joinSession("test-token")
	defer leave()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if r.h.frameOK(cancelled, w, 7) {
		t.Fatal("a cancelled connection must not send")
	}
	select {
	case <-w.gone:
		t.Fatal("one closing connection ended the session for everyone")
	default:
	}
	if !r.h.frameOK(context.Background(), w, 7) {
		t.Fatal("the session is still valid for the other connections")
	}
}

func TestAStaleTokenJoiningLateDoesNotEndTheCurrentSession(t *testing.T) {
	token, path := fileToken(t)
	r := newRig(t, Options{
		UIToken:           token,
		CheckSession:      func(context.Context) bool { return true },
		SessionCheckEvery: time.Hour,
	})
	if err := os.WriteFile(path, []byte("rotated-token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	current, leave := r.h.joinSession("rotated-token-value")
	defer leave()
	stale, leaveStale := r.h.joinSession("test-token")
	defer leaveStale()
	select {
	case <-stale.gone:
	default:
		t.Fatal("a token that is no longer current must get an ended session")
	}
	select {
	case <-current.gone:
		t.Fatal("the current session was ended by a stale token")
	default:
	}
}
