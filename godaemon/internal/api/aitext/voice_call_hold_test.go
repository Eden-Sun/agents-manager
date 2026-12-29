package aitext

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func (r *callRig) status(path string) (int, map[string]any) {
	r.t.Helper()
	resp, err := http.Get(r.srv.URL + path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m
}

func (r *callRig) waitHeld(want bool) map[string]any {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, m := r.status("/api/bots/b1/voice/call/call-1")
		if code == http.StatusOK && m["held"] == want {
			return m
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("held never became %v: %d %v", want, code, m)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitClosed(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		if ctx.Err() != nil {
			t.Fatal("the socket stayed open")
		}
	}
}

func TestAHoldMessageLeavesTheCallHeldWithItsDeadline(t *testing.T) {
	r := newCallRig(t)
	conn := r.open(`{"type":"start"}`)
	r.until(conn, isListening)
	r.send(conn, websocket.MessageText, []byte(`{"type":"hold"}`))
	waitClosed(t, conn)
	m := r.waitHeld(true)
	if m["call_id"] != "call-1" || m["bot_id"] != "b1" || m["remaining_seconds"] == nil || m["held_seconds"] == nil || m["confirmation_required"] != false || m["muted"] != false {
		t.Fatalf("status fields: %v", m)
	}
	code, _ := r.status("/api/bots/b1/voice/call/other")
	if code != http.StatusNotFound {
		t.Fatalf("another call id: %d", code)
	}
	if code, _ := r.post("/api/bots/b1/voice/call/other/hangup"); code != http.StatusNotFound {
		t.Fatalf("hangup of another call id: %d", code)
	}
	if code, _ := r.post("/api/bots/b1/voice/call/call-1/hangup"); code != http.StatusAccepted {
		t.Fatalf("hangup of the held call: %d", code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if code, _ := r.status("/api/bots/b1/voice/call/call-1"); code == http.StatusNotFound {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the held call did not end after hangup")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAStartForAHeldBotReplacesTheHeldCall(t *testing.T) {
	r := newCallRig(t)
	conn := r.open(`{"type":"start"}`)
	r.until(conn, isListening)
	r.send(conn, websocket.MessageText, []byte(`{"type":"hold"}`))
	waitClosed(t, conn)
	r.waitHeld(true)
	next := r.open(`{"type":"start"}`)
	r.until(next, isListening)
}

func TestADroppedSocketIsHeldAndResumeReattaches(t *testing.T) {
	r := newCallRig(t)
	conn := r.open(`{"type":"start"}`)
	r.until(conn, isListening)
	_ = conn.CloseNow()
	r.waitHeld(true)
	conn = r.open(`{"type":"resume","call_id":"call-1"}`)
	r.send(conn, websocket.MessageText, []byte(`{"type":"heartbeat"}`))
	r.until(conn, func(m map[string]any, _ []byte) bool { return m["type"] == "hold" && m["held"] == false })
	r.waitHeld(false)
	r.send(conn, websocket.MessageText, []byte(`{"type":"hangup"}`))
	r.ended(conn, voicecall.EndHangup)
}

func TestHeartbeatsKeepAnAttachedSocketAndSilenceHoldsIt(t *testing.T) {
	old := voiceCallIdle
	voiceCallIdle = 150 * time.Millisecond
	t.Cleanup(func() { voiceCallIdle = old })
	r := newCallRig(t)
	conn := r.open(`{"type":"start","heartbeat":true}`)
	r.until(conn, isListening)
	for range 8 {
		r.send(conn, websocket.MessageText, []byte(`{"type":"heartbeat"}`))
		time.Sleep(50 * time.Millisecond)
	}
	if m := r.waitHeld(false); m["held"] != false {
		t.Fatalf("a beating socket was held: %v", m)
	}
	waitClosed(t, conn)
	r.waitHeld(true)
}

func (r *callRig) post(path string) (int, string) {
	r.t.Helper()
	resp, err := http.Post(r.srv.URL+path, "application/json", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestAReturnAfterTheWindowNeedsConfirmation(t *testing.T) {
	r := newCallRig(t)
	conn := r.open(`{"type":"start"}`)
	r.until(conn, isListening)
	_ = conn.CloseNow()
	r.waitHeld(true)
	time.Sleep(400 * time.Millisecond)
	m := r.waitHeld(true)
	if m["confirmation_required"] != true {
		t.Fatalf("no confirmation required after the window: %v", m)
	}
	r.ended(r.open(`{"type":"resume","call_id":"call-1"}`), "confirmation_required")
	if m := r.waitHeld(true); m["confirmation_required"] != true {
		t.Fatalf("a refused return changed the hold: %v", m)
	}
	conn = r.open(`{"type":"resume","call_id":"call-1","confirm":true}`)
	r.send(conn, websocket.MessageText, []byte(`{"type":"heartbeat"}`))
	r.until(conn, isListening)
	r.waitHeld(false)
	r.send(conn, websocket.MessageText, []byte(`{"type":"hangup"}`))
	r.ended(conn, voicecall.EndHangup)
}

func TestASecondTabIsRefusedWhileTheCallIsAttached(t *testing.T) {
	r := newCallRig(t)
	first := r.open(`{"type":"start"}`)
	r.until(first, isListening)
	second := r.open(`{"type":"resume","call_id":"call-1"}`)
	r.ended(second, voicecall.RefuseAttached)
	code, _ := r.post("/api/bots/b1/voice/call/call-1/hangup")
	if code != http.StatusAccepted {
		t.Fatalf("hangup by id from another tab: %d", code)
	}
	waitClosed(t, first)
}

func TestAnOldPageWithoutHeartbeatStaysLiveWhileMuted(t *testing.T) {
	old := voiceCallIdle
	voiceCallIdle = 150 * time.Millisecond
	t.Cleanup(func() { voiceCallIdle = old })
	r := newCallRig(t)
	conn := r.open(`{"type":"start"}`)
	r.until(conn, isListening)
	r.send(conn, websocket.MessageText, []byte(`{"type":"mute","on":true}`))
	time.Sleep(20 * voiceCallIdle)
	if code, m := r.status("/api/bots/b1/voice/call/call-1"); code != http.StatusOK || m["held"] != false || m["muted"] != true {
		t.Fatalf("a muted live call from a page without heartbeats was held: %d %v", code, m)
	}
	r.send(conn, websocket.MessageText, []byte(`{"type":"hangup"}`))
	waitClosed(t, conn)
}

func TestAHeartbeatCapableLinkIsHeldAfterTheIdleWindow(t *testing.T) {
	old := voiceCallIdle
	voiceCallIdle = 150 * time.Millisecond
	t.Cleanup(func() { voiceCallIdle = old })
	r := newCallRig(t)
	conn := r.open(`{"type":"start","heartbeat":true}`)
	r.until(conn, isListening)
	r.send(conn, websocket.MessageText, []byte(`{"type":"mute","on":true}`))
	waitClosed(t, conn)
	r.waitHeld(true)
	conn = r.open(`{"type":"resume","call_id":"call-1","heartbeat":true}`)
	r.until(conn, isListening)
	waitClosed(t, conn)
	r.waitHeld(true)
}
