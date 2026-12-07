package herdr

import (
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestPaneGetNotFoundIsNil(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) { replyErr(conn, req.ID, "pane_not_found", "x") })
	p, err := NewClient(sock).PaneGet("p1")
	if err != nil || p != nil {
		t.Fatalf("want nil,nil; got %+v %v", p, err)
	}
}

func TestPaneViewportRowsFromScroll(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"pane": map[string]any{
			"pane_id": "p1", "workspace_id": "w", "tab_id": "t", "scroll": map[string]any{"viewport_rows": 42},
		}})
	})
	rows, err := NewClient(sock).PaneViewportRows("p1")
	if err != nil || rows == nil || *rows != 42 {
		t.Fatalf("rows %v %v", rows, err)
	}
}

func TestPaneReadFoldsNbspAndKeepsFormat(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		format, _ := req.Params["format"].(string)
		if format == "" {
			format = "plain"
		}
		replyOK(conn, req.ID, map[string]any{"read": map[string]any{
			"pane_id": "p1", "source": "visible", "format": format, "text": "a b", "revision": 3, "truncated": false,
		}})
	})
	c := NewClient(sock)
	plain, err := c.PaneRead("p1", "visible", 10)
	if err != nil || plain.Text != "a b" || plain.Revision != 3 {
		t.Fatalf("plain read %+v %v", plain, err)
	}
	ansi, err := c.PaneReadANSI("p1", "visible", 10)
	if err != nil || ansi.Format != "ansi" {
		t.Fatalf("ansi read %+v %v", ansi, err)
	}
}

func TestPaneSendTextChunksAndReportsPartialPaste(t *testing.T) {
	got := make(chan int, 8)
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		text := req.Params["text"].(string)
		got <- len(text)
		if strings.HasPrefix(text, "b") {
			replyErr(conn, req.ID, "internal", "boom")
			return
		}
		replyOK(conn, req.ID, map[string]any{})
	})
	c := NewClient(sock)
	if err := c.PaneSendText("p1", strings.Repeat("a", 2500)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{1000, 1000, 500} {
		if n := <-got; n != want {
			t.Fatalf("piece %d, want %d", n, want)
		}
	}
	err := c.PaneSendText("p1", strings.Repeat("a", 1000)+strings.Repeat("b", 1000))
	var pp *PartialPaste
	if !errors.As(err, &pp) || pp.SentBytes != 1000 {
		t.Fatalf("want PartialPaste with 1000 sent, got %v", err)
	}
	if NeverApplied(err) {
		t.Fatal("partial paste must not count as never applied")
	}
	<-got
	<-got
}

func TestPaneWaitForOutputTimeoutIsFalse(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		m := req.Params["match"].(map[string]any)
		if m["type"] != "substring" || m["value"] != "ready" || req.Params["timeout_ms"].(float64) != 200 {
			replyErr(conn, req.ID, "invalid", "bad params")
			return
		}
		replyErr(conn, req.ID, "timeout", "timed out")
	})
	ok, err := NewClient(sock).PaneWaitForOutput("p1", "recent", 5, "ready", 200*time.Millisecond)
	if err != nil || ok {
		t.Fatalf("want false,nil; got %v %v", ok, err)
	}
}

func TestPaneSendKeysAndPaneListFilter(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		switch req.Method {
		case "pane.list":
			ws, _ := req.Params["workspace_id"].(string)
			replyOK(conn, req.ID, map[string]any{"panes": []map[string]any{{"pane_id": ws + "-pane", "workspace_id": ws, "tab_id": "t"}}})
		default:
			keys, _ := json.Marshal(req.Params["keys"])
			replyOK(conn, req.ID, map[string]any{"keys": string(keys)})
		}
	})
	c := NewClient(sock)
	panes, err := c.PaneList("w1")
	if err != nil || len(panes) != 1 || panes[0].PaneID != "w1-pane" {
		t.Fatalf("list %+v %v", panes, err)
	}
	if err := c.PaneSendKeys("p1", []string{"Enter"}); err != nil {
		t.Fatal(err)
	}
}

func TestPaneListUnknownStatusIsUnknownNotError(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"panes": []map[string]any{
			{"pane_id": "p1", "workspace_id": "w", "tab_id": "t", "agent_status": "waiting"},
		}})
	})
	panes, err := NewClient(sock).PaneList("")
	if err != nil || len(panes) != 1 || panes[0].AgentStatus == nil || *panes[0].AgentStatus != StatusUnknown {
		t.Fatalf("list %+v %v", panes, err)
	}
}
