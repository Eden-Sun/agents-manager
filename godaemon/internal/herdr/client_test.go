package herdr

import (
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCallRoundTripAssignsSequentialIDs(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"seen": req.ID, "echo": req.Params["x"]})
	})
	c := NewClient(sock)
	for _, want := range []string{"am-0", "am-1"} {
		v, err := c.Call("ping", map[string]any{"x": "hi"})
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if err := json.Unmarshal(v, &got); err != nil {
			t.Fatal(err)
		}
		if got["seen"] != want || got["echo"] != "hi" {
			t.Fatalf("got %v, want id %s", got, want)
		}
	}
}

func TestCallRejectsEnvelopeViolations(t *testing.T) {
	cases := map[string]func(conn net.Conn, id string){
		"wrong id": func(conn net.Conn, _ string) {
			replyOK(conn, "zzz", map[string]any{})
		},
		"missing id": func(conn net.Conn, _ string) {
			writeLine(conn, map[string]any{"result": map[string]any{}})
		},
		"both result and error": func(conn net.Conn, id string) {
			writeLine(conn, map[string]any{"id": id, "result": map[string]any{}, "error": map[string]string{"code": "x", "message": "y"}})
		},
		"neither result nor error": func(conn net.Conn, id string) {
			writeLine(conn, map[string]any{"id": id})
		},
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			sock := fakeServer(t, func(conn net.Conn, req fakeReq) { reply(conn, req.ID) })
			_, err := NewClient(sock).Call("ping", map[string]any{})
			if err == nil {
				t.Fatal("want error")
			}
			if NeverApplied(err) {
				t.Fatalf("envelope violation must not count as never applied: %v", err)
			}
		})
	}
}

func TestHerdrErrorIsNeverApplied(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyErr(conn, req.ID, "pane_not_found", "gone")
	})
	_, err := NewClient(sock).Call("pane.get", map[string]any{})
	var he *HerdrError
	if !errors.As(err, &he) || he.Code != "pane_not_found" {
		t.Fatalf("want HerdrError pane_not_found, got %v", err)
	}
	if !NeverApplied(err) {
		t.Fatal("herdr error must count as never applied")
	}
	if !isNotFound(err) {
		t.Fatal("pane_not_found must count as not found")
	}
}

func TestClosedWithoutResponseIsUnknownOutcome(t *testing.T) {
	sock := fakeServer(t, func(net.Conn, fakeReq) {})
	_, err := NewClient(sock).Call("pane.send_text", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "closed connection") {
		t.Fatalf("want closed-connection error, got %v", err)
	}
	if NeverApplied(err) {
		t.Fatal("a dropped connection is not proof the request was never applied")
	}
}

func TestUnreachableSocketIsNeverApplied(t *testing.T) {
	_, err := NewClient(filepath.Join(t.TempDir(), "none.sock")).Call("ping", map[string]any{})
	var u *HerdrUnreachable
	if !errors.As(err, &u) {
		t.Fatalf("want HerdrUnreachable, got %v", err)
	}
	if !NeverApplied(err) {
		t.Fatal("unreachable socket must count as never applied")
	}
}

func TestCallTimeoutNamesMethod(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		time.Sleep(500 * time.Millisecond)
		replyOK(conn, req.ID, map[string]any{})
	})
	_, err := NewClient(sock).CallTimeout("agent.wait", map[string]any{}, 100*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "herdr rpc agent.wait timed out after 100ms") {
		t.Fatalf("want timeout error, got %v", err)
	}
}

func TestPingTracksLastPong(t *testing.T) {
	var ok atomic.Bool
	ok.Store(true)
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		if ok.Load() {
			replyOK(conn, req.ID, map[string]any{"version": "0.9.1", "protocol": 22})
			return
		}
		replyErr(conn, req.ID, "internal", "down")
	})
	c := NewClient(sock)
	p, err := c.Ping()
	if err != nil || p.Version != "0.9.1" || p.Protocol != 22 {
		t.Fatalf("ping: %+v %v", p, err)
	}
	if got, has := c.LastPong(); !has || got != p {
		t.Fatalf("last pong %+v %v", got, has)
	}
	ok.Store(false)
	if _, err := c.Ping(); err == nil {
		t.Fatal("want ping error")
	}
	if _, has := c.LastPong(); has {
		t.Fatal("failed ping must clear last pong")
	}
}

func TestProtocolSupported(t *testing.T) {
	if !ProtocolSupported(20) || !ProtocolSupported(22) || ProtocolSupported(21) {
		t.Fatal("supported protocols are 20 and 22 only")
	}
}

func TestSnippetRedactsPaneContentAndTruncates(t *testing.T) {
	if got := Snippet("pane.read", "secret screen"); got != "<13 位元組的畫面內容，不記錄>" {
		t.Fatalf("pane.read snippet leaked content: %q", got)
	}
	long := strings.Repeat("字", 300)
	got := Snippet("ping", long)
	if got != strings.Repeat("字", 200)+"…" {
		t.Fatalf("truncation: got %d runes", len([]rune(got)))
	}
}

func TestSessionSocketPaths(t *testing.T) {
	if got := SessionSocket("/h", "default"); got != "/h/.config/herdr/herdr.sock" {
		t.Fatal(got)
	}
	if got := SessionSocket("/h", "dev"); got != "/h/.config/herdr/sessions/dev/herdr.sock" {
		t.Fatal(got)
	}
}
