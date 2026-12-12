package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const liveHostsConfig = `[server]
herdr_session = "am-shadow"

[[hosts]]
name = "gpu"
ssh = "u@gpu"
herdr_session = "am-gpu"
`

func hostsCore(t *testing.T) *core {
	t.Helper()
	return shadowCore(t, func(o *options) {
		if err := os.WriteFile(filepath.Join(o.dataDir, "config.toml"), []byte(liveHostsConfig), 0o600); err != nil {
			t.Fatal(err)
		}
	})
}

func runRecovery(t *testing.T, c *core) {
	t.Helper()
	steps := slices.Clone(c.recover)
	sort.SliceStable(steps, func(i, j int) bool { return steps[i].order < steps[j].order })
	for _, s := range steps {
		if err := s.run(context.Background()); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
	}
}

func TestHostsWiringFillsItsReplayPortsFromAShadowCopyOfTheConfig(t *testing.T) {
	c := hostsCore(t)
	for name, p := range map[string]ports.ModeMarker{
		"ConfigReader": c.rt.ConfigReader, "HostRuntime": c.rt.HostRuntime, "DaemonConnection": c.rt.DaemonConnection,
		"KindProbe": c.rt.KindProbe, "RunPaneReader": c.rt.RunPaneReader, "StyledPaneReader": c.rt.StyledPaneReader, "PaneProbe": c.rt.PaneProbe,
	} {
		if p == nil || p.PortMode() != ports.ModeReplay {
			t.Fatalf("%s = %v", name, p)
		}
	}
	if c.rt.ConfigProjection == nil || c.rt.ConfigProjection.PortMode() != ports.ModeReplay {
		t.Fatalf("ConfigProjection = %v", c.rt.ConfigProjection)
	}
	if c.hosts.project.Config != projection.ConfigStore(c.hosts.cfg) || c.rt.ConfigProjection.(projection.Port).Service != c.hosts.project {
		t.Fatal("the projection must write through the same shadow config store")
	}
	if got := c.hosts.cfg.Path(); filepath.Dir(got) != c.shadowRoot {
		t.Fatalf("config store must live in the shadow dir, got %s", got)
	}
	if c.rt.ConfigReader.Path() != c.hosts.cfg.Path() {
		t.Fatal("reader and writer must be the same shadow file")
	}
	if err := c.hosts.cfg.Update(context.Background(), func(cfg *config.Config) error {
		on := true
		cfg.Server.ExternalAccess = &on
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	live, _ := os.ReadFile(filepath.Join(c.opts.dataDir, "config.toml"))
	if string(live) != liveHostsConfig {
		t.Fatalf("the live config must stay untouched:\n%s", live)
	}
}

func TestHostsAdaptersReachTheRealImplementationOnTheShadowDB(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	if _, err := c.conn.Exec(`INSERT INTO projects(id,path,label,host,created_at) VALUES('pl','/l','l','local','t'),('pg','/g','g','gpu','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('bl','pl','a','claude','h1','t'),('bg','pg','b','claude','h2','t');`); err != nil {
		t.Fatal(err)
	}
	if !db.IsShadow(c.conn) {
		t.Fatal("not a shadow DB")
	}
	if got, err := c.rt.HostRuntime.SessionForBot(ctx, "bl", "local"); err != nil || got == nil || *got != "am-shadow" {
		t.Fatalf("local session = %v %v", got, err)
	}
	if got, err := c.rt.HostRuntime.SessionForBot(ctx, "bg", "gpu"); err != nil || got != nil {
		t.Fatalf("hosts are not applied before recovery: %v %v", got, err)
	}
	if c.opts.shadowRun {
		t.Fatal("buildCore without --shadow-run")
	}
	runRecovery(t, c)
	if got, err := c.rt.HostRuntime.SessionForBot(ctx, "bg", "gpu"); err != nil || got == nil || *got != "am-gpu" {
		t.Fatalf("remote session after hosts-apply-config = %v %v", got, err)
	}
	if c.rt.DaemonConnection.DaemonConnected() {
		t.Fatal("shadow never claims a herdr connection")
	}
	before := c.deny.Calls()
	if found, err := c.rt.KindProbe.ProbeKind(ctx, "gpu", "claude"); err != nil || found != nil {
		t.Fatalf("kind probe in shadow = %v %v", found, err)
	}
	if c.deny.Calls() == before {
		t.Fatal("the kind probe must hit the deny port, not ssh")
	}
	if got, err := c.rt.RunPaneReader.ReadRunPane(ctx, "bl", nil, "p1", ports.PaneReadVisible, 10); err == nil && got != nil {
		t.Fatalf("no herdr connection in shadow: %v", *got)
	}
}

func TestExternalAccessInShadowNeverBindsAndCclassSeesTheSameStore(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	runRecovery(t, c)
	before := c.deny.Calls()
	unlock, err := c.hosts.external.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	enableErr := c.hosts.external.Enable(ctx)
	unlock()
	if enableErr == nil || c.hosts.external.AllowLAN() || c.deny.Calls() == before {
		t.Fatalf("enable in shadow must be refused by the deny port: %v", enableErr)
	}
	const token = "ui-w6-token"
	var upstream []string
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.opts.dataDir, UIToken: auth.Fixed(token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream = append(upstream, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	h := routes.Handler(http.NotFoundHandler())
	get := func(groups string) (int, map[string]any) {
		t.Setenv(deps.P2GroupsEnv, groups)
		upstream = nil
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/settings/external-access", nil)
		r.Header.Set("X-AM-Token", token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	if code, _ := get(""); code != http.StatusTeapot || len(upstream) != 1 {
		t.Fatalf("group off goes to Rust: %d %v", code, upstream)
	}
	code, body := get("cclass")
	if code != http.StatusOK || len(upstream) != 0 || body["enabled"] != false || body["available"] != false {
		t.Fatalf("group on is served by Go: %d %v %v", code, body, upstream)
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		on := true
		cfg.Server.ExternalAccess = &on
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, body := get("cclass"); body["enabled"] != true {
		t.Fatalf("cclass must read the same config store the hosts wiring writes: %v", body)
	}
}

func TestHostsWiringGivesSupervisorTheHostListAndGuardPendingSources(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	runRecovery(t, c)
	links, err := c.hostLinks(ctx)
	if err != nil || !slices.Equal(links, []health.HostLink{{Name: hosts.LocalHost}, {Name: "gpu"}}) {
		t.Fatalf("host links = %v %v", links, err)
	}
	c.hosts.conns.hooks.SetLocalHerdrConnected(true)
	if links, _ := c.hostLinks(ctx); !links[0].Connected || links[1].Connected {
		t.Fatalf("local follows the herdr link, a replay remote stays disconnected: %v", links)
	}
	c.hosts.guards.SetHost("gpu", []hostwire.PendingRestart{{BotID: "b1", BotName: "one", Kind: "claude", RunID: "r1"}})
	got, err := c.guardPending(ctx)
	if err != nil || !slices.Equal(got, []health.GuardPending{{Host: "gpu", BotID: "b1", BotName: "one", Kind: "claude", RunID: "r1"}}) {
		t.Fatalf("guard pending = %v %v", got, err)
	}
	before := len(daemonStatuses(t, c))
	c.hosts.conns.mgr.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu2", HerdrSession: "am-gpu"}})
	if got, _ := c.guardPending(ctx); len(got) != 0 {
		t.Fatalf("re-pointing a host through main's mgr forgets its pending guard restarts: %v", got)
	}
	if removed := hostRemovedEvents(t, c); len(removed) != 0 || len(daemonStatuses(t, c)) != before {
		t.Fatalf("a replaced host is not a removed host: %v", removed)
	}
	c.hosts.guards.SetHost("gpu", []hostwire.PendingRestart{{BotID: "b1", BotName: "one", Kind: "claude", RunID: "r1"}})
	c.hosts.conns.mgr.Apply(nil)
	if got, _ := c.guardPending(ctx); len(got) != 0 {
		t.Fatalf("removing a host forgets its pending guard restarts: %v", got)
	}
	if removed := hostRemovedEvents(t, c); len(removed) != 1 || removed[0]["connected"] != false || removed[0]["error"] != "removed" {
		t.Fatalf("removing a host must publish host_changed like Rust host_removed: %v", removed)
	}
	if got := daemonStatuses(t, c); len(got) != before+1 {
		t.Fatalf("removing a host must publish daemon_status once: %d -> %d", before, len(got))
	}
	fence, err := c.hosts.auth.CurrentFence(ctx, hosts.LocalHost)
	if err != nil || fence == nil || !c.hosts.authority.ConnectedAt(*fence) {
		t.Fatalf("the local fence is connected through the same link: %v %v", fence, err)
	}
}

func TestHostEventInputsShareTheHostsWiringForW8(t *testing.T) {
	c := hostsCore(t)
	in := c.hostEventInputs()
	if in.Sessions.Sessions != c.hosts.sessions || in.Restart.rt != c.hosts.cclass {
		t.Fatal("event inputs must reuse the hosts wiring's sessions and cclass runtime")
	}
	if got := in.MainSession(); got != "am-shadow" {
		t.Fatalf("main session = %q", got)
	}
	in.MainConnected(context.Background(), true)
	if !c.hosts.conns.hooks.LocalHerdrConnected() || !c.hosts.sessions.LocalConnected() {
		t.Fatal("main connected must flip the local link the sessions read")
	}
	in.MainConnected(context.Background(), false)
	if c.hosts.sessions.LocalConnected() {
		t.Fatal("main disconnected must clear the local link")
	}
	in.RefreshHerdrVersion(context.Background(), "gpu")
	in.Restart.Schedule("no-such-bot")
	ev := c.events.in
	sessions, ok1 := ev.Sessions.(hostwire.EventSessions)
	runSessions, ok2 := ev.RunSessions.(hostwire.EventSessions)
	if !ok1 || !ok2 || sessions.Sessions != c.hosts.sessions || runSessions.Sessions != c.hosts.sessions || ev.Restart != in.Restart || ev.MainSession == nil || ev.MainConnected == nil || ev.RefreshHerdrVersion == nil {
		t.Fatalf("wireEvents must hand the host inputs to W8 directly: %+v", ev)
	}
}

func daemonStatuses(t *testing.T, c *core) []map[string]any {
	t.Helper()
	backlog, _ := c.bus.Backlog(0)
	var out []map[string]any
	for _, ev := range backlog {
		if ev.Kind != eventbus.KindDaemonStatus {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(ev.Data(), &payload); err != nil {
			t.Fatal(err)
		}
		out = append(out, payload)
	}
	return out
}

func TestW8EventInputsDriveOneSharedLinkStateAndEmitDaemonStatus(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	in := c.events.in
	if got := in.MainSession(); got != "am-shadow" {
		t.Fatalf("W8 main session = %q, want the configured am-shadow", got)
	}
	sessions := c.hosts.sessions
	type want struct{ herdr, def bool }
	check := func(step string, n int, w want) {
		t.Helper()
		got := daemonStatuses(t, c)
		if len(got) != n {
			t.Fatalf("%s: daemon_status count = %d, want %d: %v", step, len(got), n, got)
		}
		if n > 0 {
			last := got[n-1]
			if last["herdr_connected"] != w.herdr || last["default_connected"] != w.def {
				t.Fatalf("%s: daemon_status = %v, want herdr %v default %v", step, last, w.herdr, w.def)
			}
		}
		if sessions.SessionConnected(hosts.LocalHost, "am-shadow") != w.herdr || sessions.SessionConnected(hosts.LocalHost, hostwire.DefaultSession) != w.def {
			t.Fatalf("%s: session lookups disagree with the emitted state", step)
		}
		if c.lcRun.run.DefaultConnected.Get() != w.def {
			t.Fatalf("%s: W1's default flag disagrees with the hosts wiring", step)
		}
		if c.rt.DaemonConnection.DaemonConnected() != w.herdr {
			t.Fatalf("%s: DaemonConnection disagrees with the main link", step)
		}
	}
	check("start", 0, want{})
	in.MainConnected(ctx, true)
	check("main up", 1, want{herdr: true})
	in.DefaultConnected(ctx, true)
	check("default up", 2, want{herdr: true, def: true})
	in.DefaultConnected(ctx, true)
	check("default up again", 2, want{herdr: true, def: true})
	in.MainConnected(ctx, false)
	check("main down", 3, want{def: true})
	in.DefaultConnected(ctx, false)
	check("default down", 4, want{})
}

func TestPaneProbeNeverReadsTheRealMachine(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if c.rt.PaneProbe.PortMode() != ports.ModeReplay {
		t.Fatal("PaneProbe must be a replay port")
	}
	pid := int32(os.Getpid())
	before := c.deny.Calls()
	ports_, known, err := c.rt.PaneProbe.ListenPorts(ctx, hosts.LocalHost, []int32{pid})
	if known || len(ports_) != 0 || !errors.Is(err, &ports.PortError{Kind: ports.PortUnavailable}) {
		t.Fatalf("our own listener %s must not be visible: ports %v known %v err %v", ln.Addr(), ports_, known, err)
	}
	tree, err := c.rt.PaneProbe.ShellTree(ctx, hosts.LocalHost, pid)
	if tree != "" || !errors.Is(err, &ports.PortError{Kind: ports.PortUnavailable}) {
		t.Fatalf("our own process tree must not be read: %q %v", tree, err)
	}
	for _, host := range []ports.HostID{hosts.LocalHost, "gpu"} {
		if dump, err := c.rt.PaneProbe.Dump(ctx, host); dump != "" || !errors.Is(err, &ports.PortError{Kind: ports.PortUnavailable}) {
			t.Fatalf("dump on %s must be refused: %q %v", host, dump, err)
		}
	}
	if got := c.deny.Calls() - before; got != 4 {
		t.Fatalf("every probe must be counted as a refusal, got %d", got)
	}
}

func hostRemovedEvents(t *testing.T, c *core) []map[string]any {
	t.Helper()
	backlog, _ := c.bus.Backlog(0)
	var out []map[string]any
	for _, ev := range backlog {
		if ev.Kind != eventbus.KindHostChanged {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(ev.Data(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload["error"] == "removed" {
			out = append(out, payload)
		}
	}
	return out
}

func TestHostsUseMainsOnlyHostauthAndMgrAndHandThemTheW6Peers(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	if c.hosts.conns == nil || c.hosts.conns.mgr.Authority() != c.hosts.auth {
		t.Fatal("W6 must reuse main's mgr built on the one hostauth")
	}
	for _, name := range c.hosts.conns.peers.missing() {
		if name == "peers.Identities" || name == "peers.Events" {
			t.Fatalf("%s is W6's and must be wired", name)
		}
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.Identities = append(cfg.Identities, tools.Identity{Kind: "claude", Name: "cc1"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ids := c.hosts.conns.peers.identities(ctx)
	if len(ids) != 1 || ids[0].Name != "cc1" {
		t.Fatalf("host detection must read the shadow config identities: %v", ids)
	}
	c.hosts.conns.hooks.SetLocalHerdrConnected(true)
	if !c.hosts.sessions.LocalConnected() || !c.rt.DaemonConnection.DaemonConnected() {
		t.Fatal("main's local herdr flag (what mgr writes) is the one W6 reads")
	}
	c.hosts.conns.hooks.SetLocalHerdrConnected(false)
	if c.hosts.sessions.LocalConnected() {
		t.Fatal("the local link must follow main's flag down too")
	}
	runRecovery(t, c)
	if _, ok := c.hosts.conns.mgr.StatusOf("gpu"); !ok {
		t.Fatal("hosts-apply-config must go through main's mgr so a run exists for gpu")
	}
	st, _ := c.hosts.link.StatusOf("gpu")
	if st.Connected {
		t.Fatalf("a replay remote never connects: %+v", st)
	}
	fence, err := c.hosts.auth.CurrentFence(ctx, "gpu")
	if err != nil || fence == nil {
		t.Fatalf("gpu fence: %v %v", fence, err)
	}
	before := c.deny.Calls()
	hostEvents{c}.HostChanged(ctx, *fence)
	var changed int
	backlog, _ := c.bus.Backlog(0)
	for _, ev := range backlog {
		if ev.Kind == eventbus.KindHostChanged {
			changed++
		}
	}
	if changed == 0 || c.deny.Calls() != before {
		t.Fatalf("HostChanged must publish through W6's HostChanges without touching the machine: changed=%d deny=%d", changed, c.deny.Calls()-before)
	}
}
