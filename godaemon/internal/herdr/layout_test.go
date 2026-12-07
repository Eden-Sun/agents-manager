package herdr

import (
	"net"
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

func TestPaneLayoutWithoutPanesIsEmptyNotAnError(t *testing.T) {
	cases := map[string]any{
		"no layout":       map[string]any{},
		"layout is a str": map[string]any{"layout": "x"},
		"no panes":        map[string]any{"layout": map[string]any{}},
		"null panes":      map[string]any{"layout": map[string]any{"panes": nil}},
		"panes not array": map[string]any{"layout": map[string]any{"panes": "p1"}},
	}
	for name, result := range cases {
		t.Run(name, func(t *testing.T) {
			sock := fakeServer(t, func(conn net.Conn, req fakeReq) { replyOK(conn, req.ID, result) })
			panes, err := NewClient(sock).PaneLayout(map[string]any{})
			if err != nil || len(panes) != 0 {
				t.Fatalf("want empty without error, got %+v %v", panes, err)
			}
		})
	}
}

func TestPaneLayoutSkipsUnparseablePanesLikeRust(t *testing.T) {
	good := map[string]any{"pane_id": "p1", "rect": map[string]any{"width": 80, "height": 24}}
	bad := []any{
		map[string]any{"pane_id": "p2"},
		map[string]any{"pane_id": "p3", "rect": map[string]any{"width": 80}},
		map[string]any{"pane_id": nil, "rect": map[string]any{"width": 1, "height": 1}},
		map[string]any{"rect": map[string]any{"width": 1, "height": 1}},
		map[string]any{"pane_id": 7, "rect": map[string]any{"width": 1, "height": 1}},
		map[string]any{"pane_id": "p4", "rect": map[string]any{"width": "80", "height": 24}},
		map[string]any{"pane_id": "p5", "rect": map[string]any{"width": -1, "height": 24}},
		map[string]any{"pane_id": "p6", "rect": map[string]any{"width": 80.5, "height": 24}},
		map[string]any{"pane_id": "p7", "rect": map[string]any{"width": nil, "height": 24}},
		map[string]any{"pane_id": "p8", "rect": nil},
		"not an object",
	}
	panes := append([]any{good}, bad...)
	panes = append(panes, map[string]any{"pane_id": "p9", "rect": map[string]any{"width": 4294967297, "height": 24}})
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"layout": map[string]any{"panes": panes}})
	})
	c := NewClient(sock)
	got, err := c.PaneLayout(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].PaneID != "p1" || got[0].Width != 80 || got[0].Height != 24 || got[1].PaneID != "p9" || got[1].Width != 1 {
		t.Fatalf("only the parseable panes are kept (width truncated to u32 like Rust): %+v", got)
	}
	if _, found, err := c.PaneSize("p2"); err != nil || found {
		t.Fatalf("a skipped pane is not found: %v %v", found, err)
	}
}
