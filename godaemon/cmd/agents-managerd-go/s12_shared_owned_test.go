package main

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/probews"
)

const s12Socket = "/run/s12.sock"

func s12Core(t *testing.T) *core {
	t.Helper()
	c := shadowCore(t, nil)
	log := portstest.NewCallLog()
	herdr := portstest.NewFakeHerdrPort(log)
	herdr.SetProbeSocket(s12Socket)
	runtime := portstest.NewFakeHostRuntime(log)
	fence := ports.HostFence{HostID: "local", Generation: 1}
	runtime.SetFence("local", fence)
	runtime.SetConnected(fence, "test", true)
	c.rt.HerdrPort, c.rt.HostRuntime = herdr, runtime
	return c
}

func s12Snapshot(t *testing.T) json.RawMessage {
	t.Helper()
	pane := func(workspace, id string) map[string]any {
		return map[string]any{"pane_id": id, "workspace_id": workspace, "tab_id": workspace + ":t1", "cwd": "/home/u", "agent": nil, "revision": 1}
	}
	raw, err := json.Marshal(map[string]any{
		"workspaces": []map[string]any{
			{"workspace_id": "w1", "label": "am-quota-claude-mine"},
			{"workspace_id": "wQ1795", "label": "renamed"},
		},
		"panes": []map[string]any{pane("w1", "w1:pB"), pane("wQ1795", "wQ1795:p1")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func s12Scan(t *testing.T, c *core, snapshot json.RawMessage) int {
	t.Helper()
	out, err := c.run.reconcile.scan.ScanSnapshot(context.Background(), "local", snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return out.Panes
}

func s12PaneIDs(t *testing.T, c *core) []string {
	t.Helper()
	return l3Rows(t, c, "SELECT pane_id FROM panes WHERE host='local' ORDER BY pane_id")
}

func s12WantPanes(t *testing.T, c *core, want ...string) {
	t.Helper()
	if got := s12PaneIDs(t, c); !reflect.DeepEqual(got, want) {
		t.Fatalf("panes table = %v, want %v", got, want)
	}
}

func s12Rewire(t *testing.T, c *core, clock *portstest.FakeClock) {
	t.Helper()
	c.lcPoll.probes = probews.New(clock, c.rt.LocalFS)
	if err := wireRunnersPanes(c, &reconcileWorld{c: c, live: c.run.reconcile.live}); err != nil {
		t.Fatal(err)
	}
}

func TestS12ScanSkipsAPaneOfTheRegisteredProbeWorkspaceEvenAfterItWasRenamed(t *testing.T) {
	c := s12Core(t)
	c.lcPoll.probes.Register(context.Background(), s12Socket, "wQ1795")

	if got := s12Scan(t, c, s12Snapshot(t)); got != 1 {
		t.Fatalf("scanned panes = %d, want 1", got)
	}

	s12WantPanes(t, c, "w1:pB")
}

func TestS12UnownedNotificationNamesOnlyThePaneOfTheWorkspaceThatIsNotTheProbe(t *testing.T) {
	c := s12Core(t)
	ctx := context.Background()
	c.lcPoll.probes.Register(ctx, s12Socket, "wQ1795")
	s12Scan(t, c, s12Snapshot(t))
	l3Exec(t, c, "UPDATE panes SET first_seen=? WHERE host='local' AND pane_id='w1:pB'", db.IsoIn(-61))

	sent, err := c.run.reconcile.scan.NotifyCount(ctx, "local")

	if err != nil {
		t.Fatal(err)
	}
	if sent != 1 {
		t.Fatalf("NotifyCount = %d, want 1", sent)
	}
	got := l3Rows(t, c, "SELECT json_extract(payload_json,'$.pane_id') FROM supervisor_inbox WHERE kind='pane_unowned'")
	if !reflect.DeepEqual(got, []string{"w1:pB"}) {
		t.Fatalf("pane_unowned inbox rows = %v, want [w1:pB]", got)
	}
}

func TestS12ReleasedAndClosedProbeWorkspaceIsIgnoredOnlyForTheGraceThenScanned(t *testing.T) {
	c := s12Core(t)
	ctx := context.Background()
	clock := portstest.NewFakeClock(ports.UnixMillis(1_700_000_000_000))
	s12Rewire(t, c, clock)
	release := c.lcPoll.probes.Register(ctx, s12Socket, "wQ1795")
	release()
	c.lcPoll.probes.Closed(ctx, s12Socket, "wQ1795")

	s12Scan(t, c, s12Snapshot(t))
	s12WantPanes(t, c, "w1:pB")

	clock.Advance(probews.Grace + time.Second)
	s12Scan(t, c, s12Snapshot(t))
	s12WantPanes(t, c, "w1:pB", "wQ1795:p1")
}

func TestS12ReleasedProbeWorkspaceThatWasNeverClosedStaysIgnoredAfterTheGrace(t *testing.T) {
	c := s12Core(t)
	ctx := context.Background()
	clock := portstest.NewFakeClock(ports.UnixMillis(1_700_000_000_000))
	s12Rewire(t, c, clock)
	release := c.lcPoll.probes.Register(ctx, s12Socket, "wQ1795")
	release()

	clock.Advance(probews.Grace + time.Second)
	s12Scan(t, c, s12Snapshot(t))

	s12WantPanes(t, c, "w1:pB")
}

func TestS12ProbeWorkspaceRegisteredOnAnotherSocketDoesNotHideThisHostsWorkspace(t *testing.T) {
	c := s12Core(t)
	c.lcPoll.probes.Register(context.Background(), "/run/other.sock", "wQ1795")

	if got := s12Scan(t, c, s12Snapshot(t)); got != 2 {
		t.Fatalf("scanned panes = %d, want 2", got)
	}

	s12WantPanes(t, c, "w1:pB", "wQ1795:p1")
}
