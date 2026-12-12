package main

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/probews"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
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

type s12Hosts struct{}

func (s12Hosts) ClientFor(_ context.Context, host string) (ports.HostFence, ports.SessionID, error) {
	return ports.HostFence{HostID: ports.HostID(host), Generation: 1}, "am-shared", nil
}

func (s12Hosts) SessionForHost(context.Context, string) (ports.SessionID, bool) {
	return "am-shared", true
}

func (s12Hosts) Home(context.Context, string) (string, error) { return "/home/u", nil }

func s12Shells(t *testing.T, c *core) *hostshell.Service {
	t.Helper()
	shared := c.run.reconcile
	svc, err := hostshell.New(hostshell.Deps{
		Store: c.store, Hosts: s12Hosts{}, Herdr: c.rt.HerdrPort, Probe: c.rt.PaneProbe,
		Hints:   spawnhints.Store{DB: c.store, Clock: c.rt.Clock, Sessions: apiRelaySessions{c.hosts.sessions, c.rt.Mode}},
		Tracked: shared.panes, Side: &hostshell.Effects{Drafts: shared.side}, Live: shared.live, Now: c.rt.Clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.hostSvc.shells = svc
	return svc
}

func s12Owned(t *testing.T, c *core, host string) *sharedOwned {
	t.Helper()
	owned, shared, err := (&reconcileWorld{c: c}).Owned(context.Background(), host)
	if err != nil {
		t.Fatal(err)
	}
	if !shared || owned == nil {
		t.Fatalf("Owned(%q) shared=%v owned=%v", host, shared, owned)
	}
	return owned
}

func s12SharedHosts(t *testing.T, c *core) {
	t.Helper()
	if err := c.hosts.cfg.Update(context.Background(), func(cfg *config.Config) error {
		cfg.Hosts = append(cfg.Hosts,
			config.HostCfg{Name: "shared", SSH: "u@shared", SSHPort: 22, HerdrSession: "am-shared", SharedSession: true},
			config.HostCfg{Name: "gpu", SSH: "u@gpu", SSHPort: 22, HerdrSession: "am-gpu"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func s12Bot(t *testing.T, c *core, project, host, bot string) {
	t.Helper()
	l3Exec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('"+project+"','/srv/"+project+"','"+project+"','"+host+"','2026-12-12T00:00:00.000Z') ON CONFLICT(id) DO NOTHING;"+
		"INSERT INTO bots (id, project_id, name, kind, inject_hooks, hook_token, created_at) VALUES ('"+bot+"','"+project+"','"+bot+"','claude',1,'h-"+bot+"','2026-12-12T00:00:00.000Z');")
}

func TestS12SharedHostOwnsItsOwnSpawnHintsPreviewsAndShells(t *testing.T) {
	c := shadowCore(t, nil)
	s12SharedHosts(t, c)
	c.rt.HerdrPort = portstest.NewFakeHerdrPort(portstest.NewCallLog())
	svc := s12Shells(t, c)
	s12Bot(t, c, "p-sh", "shared", "b-sh")
	l3Exec(t, c, "INSERT INTO spawn_hints (pane_id, host, bot_id, created_at) VALUES ('wK:p1','shared','b-sh','"+db.Now()+"');"+
		"INSERT INTO bot_previews (bot_id, host, pane_id, status, updated_at) VALUES ('b-sh','shared','wP:p1','running','"+db.Now()+"');")
	own, err := svc.Open(context.Background(), "shared", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.Open(context.Background(), "gpu", nil)
	if err != nil {
		t.Fatal(err)
	}

	owned := s12Owned(t, c, "shared")
	if !owned.Panes["wK:p1"] || !owned.Panes["wP:p1"] || !owned.Panes[own.PaneID] || !owned.Workspaces[own.WorkspaceID] {
		t.Fatalf("shared owned panes=%v workspaces=%v", owned.Panes, owned.Workspaces)
	}
	if owned.Panes[other.PaneID] || owned.Workspaces[other.WorkspaceID] {
		t.Fatal("a shell opened on another host must not count as the shared host's")
	}
}

func TestS12HandedOffProjectsWorkspaceAndPanesAreNotOwnedHere(t *testing.T) {
	c := shadowCore(t, nil)
	s12SharedHosts(t, c)
	s12Bot(t, c, "p-sh", "shared", "b-sh")
	s12Bot(t, c, "p-ho", "shared", "b-ho")
	l3Exec(t, c, "UPDATE projects SET workspace_id='wT', handed_off_to='other' WHERE id='p-ho';"+
		"INSERT INTO spawn_hints (pane_id, host, bot_id, created_at) VALUES ('wT:p1','shared','b-ho','"+db.Now()+"');"+
		"INSERT INTO bot_previews (bot_id, host, pane_id, status, updated_at) VALUES ('b-ho','shared','wT:preview1','running','"+db.Now()+"');"+
		"INSERT INTO runs (id, bot_id, state, agent_status, pane_id, workspace_id, tab_id, herdr_session, started_at) VALUES ('r-ho','b-ho','running','idle','wT:run1','wT','wT:t1','am-shared','"+db.Now()+"');"+
		"INSERT INTO runs (id, bot_id, state, agent_status, pane_id, workspace_id, tab_id, herdr_session, started_at) VALUES ('r-sh','b-sh','running','idle','wR:r1','wR','wR:t1','am-shared','"+db.Now()+"');")

	owned := s12Owned(t, c, "shared")
	if owned.Workspaces["wT"] || owned.Panes["wT:p1"] || owned.Panes["wT:preview1"] || owned.Panes["wT:run1"] {
		t.Fatalf("handed-off project leaked: workspaces=%v panes=%v", owned.Workspaces, owned.Panes)
	}
	if !owned.Panes["wR:r1"] {
		t.Fatalf("the shared host's own run pane must stay owned: panes=%v", owned.Panes)
	}
}

func TestS12SharedOwnedIsNilForAHostWithoutSharedSessionOrForLocal(t *testing.T) {
	c := shadowCore(t, nil)
	s12SharedHosts(t, c)
	for _, host := range []string{"gpu", "local"} {
		owned, shared, err := (&reconcileWorld{c: c}).Owned(context.Background(), host)
		if owned != nil || shared || err != nil {
			t.Fatalf("Owned(%q) = (%v, %v, %v), want (nil, false, nil)", host, owned, shared, err)
		}
	}
}

func TestS12SpawnHintsCountAsOwnedOnlyInsideTheirMaxAge(t *testing.T) {
	c := shadowCore(t, nil)
	s12SharedHosts(t, c)
	s12Bot(t, c, "p-sh", "shared", "b-sh")
	maxAge := int64(spawnhints.MaxAge.Seconds())
	l3Exec(t, c, "INSERT INTO spawn_hints (pane_id, host, bot_id, created_at) VALUES ('old:p1','shared','b-sh','"+db.IsoIn(-maxAge-1)+"');"+
		"INSERT INTO spawn_hints (pane_id, host, bot_id, created_at) VALUES ('edge:p1','shared','b-sh','"+db.IsoIn(-(maxAge-60))+"');")

	owned := s12Owned(t, c, "shared")
	if owned.Panes["old:p1"] {
		t.Fatal("a spawn hint older than MaxAge must not count as owned")
	}
	if !owned.Panes["edge:p1"] {
		t.Fatal("a spawn hint one minute inside MaxAge must count as owned")
	}
}
