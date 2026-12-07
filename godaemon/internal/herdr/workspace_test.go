package herdr

import (
	"net"
	"strings"
	"testing"
)

func TestWorkspaceListParsesOptionalLabelAndRejectsNullPaneCount(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"workspaces": []map[string]any{
			{"workspace_id": "w1", "label": "proj", "pane_count": 2},
			{"workspace_id": "w2"},
		}})
	})
	ws, err := NewClient(sock).WorkspaceList()
	if err != nil || len(ws) != 2 || ws[0].Label == nil || *ws[0].Label != "proj" || ws[0].PaneCount != 2 || ws[1].Label != nil {
		t.Fatalf("list %+v %v", ws, err)
	}
	bad := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"workspaces": []map[string]any{{"workspace_id": "w1", "pane_count": nil}}})
	})
	if _, err := NewClient(bad).WorkspaceList(); err == nil || !strings.Contains(err.Error(), "pane_count") {
		t.Fatalf("null pane_count must fail, got %v", err)
	}
}

func TestWorkspaceListRequiresWorkspaceID(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"workspaces": []map[string]any{{"label": "x"}}})
	})
	if _, err := NewClient(sock).WorkspaceList(); err == nil || !strings.Contains(err.Error(), "workspace_id") {
		t.Fatalf("missing workspace_id must fail, got %v", err)
	}
}

func TestWorkspaceGetNotFoundIsNil(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyErr(conn, req.ID, "workspace_not_found", "gone")
	})
	ws, err := NewClient(sock).WorkspaceGet("w1")
	if err != nil || ws != nil {
		t.Fatalf("want nil,nil; got %+v %v", ws, err)
	}
}

func TestWorkspaceGetUnwrapsWorkspace(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		if req.Params["workspace_id"] != "w1" {
			replyErr(conn, req.ID, "invalid", "bad params")
			return
		}
		replyOK(conn, req.ID, map[string]any{"workspace": map[string]any{"workspace_id": "w1", "pane_count": 3}})
	})
	ws, err := NewClient(sock).WorkspaceGet("w1")
	if err != nil || ws == nil || ws.WorkspaceID != "w1" || ws.PaneCount != 3 {
		t.Fatalf("got %+v %v", ws, err)
	}
}

func TestWorkspaceCreateReturnsWorkspaceAndRootPane(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		if req.Method != "workspace.create" || req.Params["focus"] != false || req.Params["label"] != "x" || req.Params["cwd"] != "/tmp" {
			replyErr(conn, req.ID, "invalid", "bad params")
			return
		}
		replyOK(conn, req.ID, map[string]any{
			"workspace": map[string]any{"workspace_id": "w9", "pane_count": 1},
			"root_pane": map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "tab_id": "w9:t1"},
		})
	})
	ws, pane, err := NewClient(sock).WorkspaceCreate("/tmp", "x", map[string]any{})
	if err != nil || ws.WorkspaceID != "w9" || pane.PaneID != "w9:p1" {
		t.Fatalf("create %+v %+v %v", ws, pane, err)
	}
}

func TestWorkspaceCreateNeedsBothHalves(t *testing.T) {
	cases := map[string]map[string]any{
		"missing root_pane": {"workspace": map[string]any{"workspace_id": "w9"}},
		"null workspace":    {"workspace": nil, "root_pane": map[string]any{"pane_id": "p", "workspace_id": "w", "tab_id": "t"}},
	}
	for name, result := range cases {
		t.Run(name, func(t *testing.T) {
			sock := fakeServer(t, func(conn net.Conn, req fakeReq) { replyOK(conn, req.ID, result) })
			if _, _, err := NewClient(sock).WorkspaceCreate("/tmp", "x", nil); err == nil {
				t.Fatal("must fail")
			}
		})
	}
}

func TestWorkspaceCloseSendsID(t *testing.T) {
	seen := make(chan any, 1)
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		seen <- req.Params["workspace_id"]
		replyOK(conn, req.ID, map[string]any{})
	})
	if err := NewClient(sock).WorkspaceClose("w1"); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != "w1" {
		t.Fatalf("sent %v", got)
	}
}

func TestTabCreateReturnsRootPaneAndSendsParams(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		if req.Method != "tab.create" || req.Params["workspace_id"] != "w1" || req.Params["cwd"] != "/tmp" || req.Params["label"] != "bot" || req.Params["focus"] != false {
			replyErr(conn, req.ID, "invalid", "bad params")
			return
		}
		replyOK(conn, req.ID, map[string]any{
			"tab":       map[string]any{"tab_id": "w1:t5", "workspace_id": "w1"},
			"root_pane": map[string]any{"pane_id": "w1:p5", "workspace_id": "w1", "tab_id": "w1:t5"},
		})
	})
	pane, err := NewClient(sock).TabCreate("w1", "/tmp", "bot", map[string]any{})
	if err != nil || pane.PaneID != "w1:p5" || pane.TabID != "w1:t5" {
		t.Fatalf("tab.create %+v %v", pane, err)
	}
}

func TestTabListParsesAndRequiresTabID(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"tabs": []map[string]any{{"tab_id": "w1:t1", "pane_count": 2}, {"tab_id": "w1:t2"}}})
	})
	tabs, err := NewClient(sock).TabList("w1")
	if err != nil || len(tabs) != 2 || tabs[0].PaneCount != 2 || tabs[1].PaneCount != 0 {
		t.Fatalf("list %+v %v", tabs, err)
	}
	bad := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"tabs": []map[string]any{{"pane_count": 1}}})
	})
	if _, err := NewClient(bad).TabList("w1"); err == nil || !strings.Contains(err.Error(), "tab_id") {
		t.Fatalf("missing tab_id must fail, got %v", err)
	}
}

func TestTabCloseGoneIsFalseAndRenameSendsLabel(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		if req.Method == "tab.close" {
			replyErr(conn, req.ID, "tab_not_found", "reaped")
			return
		}
		replyOK(conn, req.ID, map[string]any{})
	})
	c := NewClient(sock)
	closed, err := c.TabClose("w1:t1")
	if err != nil || closed {
		t.Fatalf("gone tab: want false,nil; got %v %v", closed, err)
	}
	if err := c.TabRename("w1:t1", "renamed"); err != nil {
		t.Fatal(err)
	}
}

func TestSessionSnapshotUnwrapsAndRejectsEnvelopeWithoutSnapshot(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"type": "session_snapshot", "snapshot": map[string]any{"workspaces": []any{}}})
	})
	raw, err := NewClient(sock).SessionSnapshot()
	if err != nil || string(raw) != `{"workspaces":[]}` {
		t.Fatalf("snapshot %s %v", raw, err)
	}
	bad := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"type": "session_snapshot"})
	})
	if _, err := NewClient(bad).SessionSnapshot(); err == nil || !strings.Contains(err.Error(), "snapshot") {
		t.Fatalf("envelope without snapshot must fail, got %v", err)
	}
}
