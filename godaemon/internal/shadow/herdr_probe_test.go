package shadow

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestShadowRecordsTheProbeSessionAndWorkspaceCloseAsIntentsWithoutRunningThem(t *testing.T) {
	ctx := context.Background()
	h := NewReplayHerdr(nil, nil)
	local := ports.HostFence{HostID: ports.ProbeSessionHost, Generation: 3}
	s, err := h.EnsureProbeSession(ctx, local)
	if err != nil || s != ports.ProbeSession {
		t.Fatal(s, err)
	}
	if _, err := h.EnsureProbeSession(ctx, ports.HostFence{HostID: "m4p"}); err == nil {
		t.Fatal("遠端主機沒有探測 session")
	}
	if err := h.WorkspaceClose(ctx, local, s, "w7"); err != nil {
		t.Fatal(err)
	}
	got := h.Intents()
	if len(got) != 2 || got[0].Method != "probe_session.ensure" || got[1].Method != "workspace.close" ||
		got[1].Session != "am-quota" || string(got[1].Params) != `{"workspace_id":"w7"}` {
		t.Fatal(got)
	}
	failing := NewReplayHerdr(nil, []HerdrRPCEntry{{Method: "workspace.close", OK: false, Error: "gone"}})
	if err := failing.WorkspaceClose(ctx, local, s, "w7"); err == nil {
		t.Fatal("錄到的錯誤要回傳")
	}
}
