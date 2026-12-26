package ws

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/phoneuse"
)

func TestAPageReportsPhoneUseUntilItsSocketCloses(t *testing.T) {
	pages := phoneuse.New(time.Now)
	r := newRig(t, Options{Pages: pages})
	conn := r.dial(t, "")
	if err := conn.Write(ctxT(t), websocket.MessageText, []byte(`{"type":"phone_use","phone":true,"visible":true,"idle_ms":0}`)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the report did not arrive", pages.InUse)
	_ = conn.Close(websocket.StatusNormalClosure, "")
	eventually(t, "the closed socket still counts", func() bool { return !pages.InUse() })
}

func TestABotCannotOpenTheSocketThatReportsPhoneUse(t *testing.T) {
	pages := phoneuse.New(time.Now)
	r := newRig(t, Options{Pages: pages})
	h := http.Header{}
	h.Set("X-AM-Bot-Id", "b")
	h.Set("X-AM-Bot-Token", "t")
	for _, query := range []string{"/ws?token=test-token", "/ws"} {
		conn, resp, err := websocket.Dial(context.Background(), r.url+query, &websocket.DialOptions{HTTPHeader: h})
		if err == nil {
			_ = conn.CloseNow()
			t.Fatal("a bot principal opened the page socket")
		}
		if resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("response = %v", resp)
		}
	}
	if pages.InUse() {
		t.Fatal("a refused bot reported phone use")
	}
}
