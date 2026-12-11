package portstest

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestTheFakeClosesAWorkspaceWithItsPanesAndOnlyStartsTheProbeSessionLocally(t *testing.T) {
	ctx := context.Background()
	h := NewFakeHerdrPort(nil)
	local := ports.HostFence{HostID: ports.ProbeSessionHost}
	s, err := h.EnsureProbeSession(ctx, local)
	if err != nil || s != "am-quota" {
		t.Fatal(s, err)
	}
	if _, err := h.EnsureProbeSession(ctx, ports.HostFence{HostID: "m4p"}); err == nil {
		t.Fatal("遠端主機沒有探測 session")
	}
	ws, pane, err := h.WorkspaceCreate(ctx, local, s, "/tmp", "am-quota-agy", nil)
	if err != nil {
		t.Fatal(err)
	}
	keep, _, _ := h.WorkspaceCreate(ctx, local, s, "/tmp", "other", nil)
	if err := h.WorkspaceClose(ctx, local, s, ws.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := h.WorkspaceList(ctx, local, s); len(list) != 1 || list[0].ID != keep.ID {
		t.Fatal(list)
	}
	if p, _ := h.PaneGet(ctx, local, s, pane.ID); p != nil {
		t.Fatal("關掉 workspace 連帶它的 pane")
	}
	h.EnqueueErr("workspace.close", errors.New("refused"))
	if err := h.WorkspaceClose(ctx, local, s, keep.ID); err == nil {
		t.Fatal("可注入失敗")
	}
	var closes int
	for _, c := range h.CallsSnapshot() {
		if c.Method == "workspace.close" && c.Session == ports.ProbeSession {
			closes++
		}
	}
	if closes != 2 {
		t.Fatal(closes)
	}
}

func TestAWorkspaceCreatedAfterAnEarlierOneClosedNeverReusesALiveID(t *testing.T) {
	ctx := context.Background()
	h := NewFakeHerdrPort(nil)
	fence := ports.HostFence{HostID: ports.ProbeSessionHost}
	s := ports.ProbeSession
	a, _, _ := h.WorkspaceCreate(ctx, fence, s, "/a", "a", nil)
	b, bPane, _ := h.WorkspaceCreate(ctx, fence, s, "/b", "b", nil)
	if err := h.WorkspaceClose(ctx, fence, s, a.ID); err != nil {
		t.Fatal(err)
	}
	c, cPane, err := h.WorkspaceCreate(ctx, fence, s, "/c", "c", nil)
	if err != nil || c.ID == b.ID || cPane.ID == bPane.ID || c.ID == a.ID {
		t.Fatal("a new workspace gets an id no workspace has had", a, b, c, bPane, cPane, err)
	}
	for _, want := range []struct {
		ws    ports.HerdrWorkspaceInfo
		pane  ports.HerdrPaneInfo
		label string
		cwd   string
	}{{b, bPane, "b", "/b"}, {c, cPane, "c", "/c"}} {
		ws, _ := h.WorkspaceGet(ctx, fence, s, want.ws.ID)
		pane, _ := h.PaneGet(ctx, fence, s, want.pane.ID)
		if ws == nil || ws.Label != want.label || pane == nil || pane.WorkspaceID != want.ws.ID || pane.Cwd != want.cwd {
			t.Fatal("b and c are looked up independently", want.label, ws, pane)
		}
	}
	if err := h.WorkspaceClose(ctx, fence, s, b.ID); err != nil {
		t.Fatal(err)
	}
	if ws, _ := h.WorkspaceGet(ctx, fence, s, c.ID); ws == nil || ws.Label != "c" {
		t.Fatal("cleaning up b by its id leaves c open", ws)
	}
	if p, _ := h.PaneGet(ctx, fence, s, cPane.ID); p == nil {
		t.Fatal("c keeps its root pane")
	}
	if p, _ := h.PaneGet(ctx, fence, s, bPane.ID); p != nil {
		t.Fatal("b's pane went with b")
	}
	if err := h.WorkspaceClose(ctx, fence, s, c.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := h.WorkspaceList(ctx, fence, s); len(list) != 0 {
		t.Fatal(list)
	}
}

func TestARootPaneNeverTakesTheIDOfAPaneAddedToALiveWorkspace(t *testing.T) {
	ctx := context.Background()
	h := NewFakeHerdrPort(nil)
	fence := ports.HostFence{HostID: ports.ProbeSessionHost}
	s := ports.ProbeSession
	a, _, _ := h.WorkspaceCreate(ctx, fence, s, "/a", "a", nil)
	b, _, _ := h.WorkspaceCreate(ctx, fence, s, "/b", "b", nil)
	if err := h.WorkspaceClose(ctx, fence, s, a.ID); err != nil {
		t.Fatal(err)
	}
	added := ports.HerdrPaneInfo{ID: "pane-ws-3", WorkspaceID: b.ID, Cwd: "/b/split"}
	h.SetPane(added)
	c, cPane, err := h.WorkspaceCreate(ctx, fence, s, "/c", "c", nil)
	if err != nil || cPane.ID == added.ID {
		t.Fatal("c's root pane avoids a pane id b still holds", cPane, err)
	}
	if p, _ := h.PaneGet(ctx, fence, s, added.ID); p == nil || p.WorkspaceID != b.ID || p.Cwd != "/b/split" {
		t.Fatal("b's added pane stays b's after c is created", p)
	}
	if err := h.WorkspaceClose(ctx, fence, s, c.ID); err != nil {
		t.Fatal(err)
	}
	if p, _ := h.PaneGet(ctx, fence, s, added.ID); p == nil || p.WorkspaceID != b.ID {
		t.Fatal("closing c leaves b's added pane", p)
	}
}
