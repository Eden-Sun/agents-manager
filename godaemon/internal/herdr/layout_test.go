package herdr

import (
	"net"
	"strings"
	"testing"
)

func TestPaneSizeFindsPaneInLayout(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		if req.Method != "pane.layout" || req.Params["pane_id"] == nil {
			replyErr(conn, req.ID, "invalid", "bad params")
			return
		}
		replyOK(conn, req.ID, map[string]any{"layout": map[string]any{"panes": []map[string]any{
			{"pane_id": "p1", "rect": map[string]any{"width": 80, "height": 24}},
		}}})
	})
	c := NewClient(sock)
	p, found, err := c.PaneSize("p1")
	if err != nil || !found || p.Width != 80 || p.Height != 24 {
		t.Fatalf("size %+v %v %v", p, found, err)
	}
	if _, found, err := c.PaneSize("p9"); err != nil || found {
		t.Fatalf("absent pane: want not found, got %v %v", found, err)
	}
}

func TestPaneLayoutRejectsMalformedPanes(t *testing.T) {
	cases := map[string]map[string]any{
		"no layout":           {},
		"no panes":            {"layout": map[string]any{}},
		"null panes":          {"layout": map[string]any{"panes": nil}},
		"no rect":             {"layout": map[string]any{"panes": []map[string]any{{"pane_id": "p1"}}}},
		"rect without height": {"layout": map[string]any{"panes": []map[string]any{{"pane_id": "p1", "rect": map[string]any{"width": 80}}}}},
		"null pane_id":        {"layout": map[string]any{"panes": []map[string]any{{"pane_id": nil, "rect": map[string]any{"width": 1, "height": 1}}}}},
	}
	for name, result := range cases {
		t.Run(name, func(t *testing.T) {
			sock := fakeServer(t, func(conn net.Conn, req fakeReq) { replyOK(conn, req.ID, result) })
			_, _, err := NewClient(sock).PaneSize("p1")
			if err == nil || !strings.Contains(err.Error(), "pane.layout") {
				t.Fatalf("must fail, got %v", err)
			}
		})
	}
}
