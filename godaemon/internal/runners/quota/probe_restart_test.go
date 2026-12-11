package quota

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/probews"
)

type socketPane struct {
	*fakeProbePane
	socket string
}

func (p socketPane) Socket() string { return p.socket }

func TestALeftoverFromTheRustDaemonIsSweptOnItsOwnSocketOnly(t *testing.T) {
	ctx := context.Background()
	const quotaSock, mainSock = "/home/u/.config/herdr/sessions/am-quota/herdr.sock", "/tmp/am/m4p.sock"
	clock := stepClock{portstest.NewFakeClock(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).UnixMilli())}
	files := portstest.NewFakeLocalFS(nil)
	files.Mkdir("/data")
	_ = files.WriteFileAtomic(ctx, "/data/"+probews.FileName, []byte(`[{"socket":"`+quotaSock+`","workspace_id":"w1"}]`), 0o600)
	reg := probews.New(clock, files)
	reg.Init(ctx, "/data")
	local, remote := socketPane{newFakeProbePane(), quotaSock}, socketPane{newFakeProbePane(), mainSock}
	for _, p := range []socketPane{local, remote} {
		if id, _, _ := p.WorkspaceCreate(ctx, "/tmp", "am-quota-claude", nil); id != "w1" {
			t.Fatal(id)
		}
	}
	m := MarkedPane{Clock: clock, Probe: reg}
	m.SweepLeftovers(ctx, remote, "stale")
	if len(remote.labels()) != 1 || len(local.labels()) != 1 || len(reg.Leftovers(quotaSock)) != 1 {
		t.Fatal("w1 on another host's socket is somebody else's workspace", remote.labels(), local.labels())
	}
	m.SweepLeftovers(ctx, local, "stale")
	if len(local.labels()) != 0 || len(remote.labels()) != 1 || len(reg.Leftovers(quotaSock)) != 0 {
		t.Fatal("the leftover is closed on the socket it was registered under", local.labels(), remote.labels())
	}
	if raw, err := files.ReadFile(ctx, "/data/"+probews.FileName, 1<<20); err != nil || string(raw) != "[]" {
		t.Fatalf("%s %v", raw, err)
	}
}
