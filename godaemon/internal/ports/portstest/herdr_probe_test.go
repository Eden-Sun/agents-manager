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
