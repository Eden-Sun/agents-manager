package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func apibotStep(t *testing.T, c *core) step {
	t.Helper()
	for _, s := range c.recover {
		if s.name == apibotBarrierStep {
			return s
		}
	}
	t.Fatal("apibot startup barrier is not registered")
	return step{}
}

func seedAPIBot(t *testing.T, c *core) string {
	t.Helper()
	ctx := context.Background()
	if _, err := c.conn.ExecContext(ctx, "INSERT INTO projects(id,path,label,created_at) VALUES('p-w4','/tmp/w4','w4','2026-12-10T00:00:00.000Z')"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conn.ExecContext(ctx, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b-w4','p-w4','w4','claude-api','fixture','2026-12-10T00:00:00.000Z')"); err != nil {
		t.Fatal(err)
	}
	return "b-w4"
}

func TestAPIBotWiringHasNoHoles(t *testing.T) {
	c := shadowCore(t, nil)
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	w := reflect.ValueOf(c.apibot)
	for i := 0; i < w.NumField(); i++ {
		if w.Field(i).IsNil() {
			t.Errorf("apibotWiring.%s is nil", w.Type().Field(i).Name)
		}
	}
	for path := range allowedNil {
		if len(path) >= 6 && path[:6] == "apibot" {
			t.Errorf("apibot needs no allowedNil entry, found %s", path)
		}
	}
}

func TestAPIBotBarrierRunsBeforeReconcileAndOpensTheGate(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	s := apibotStep(t, c)
	if s.order != apibotBarrierOrder || s.order >= 90 {
		t.Fatalf("barrier order = %d, must be %d and before reconcile (90)", s.order, apibotBarrierOrder)
	}
	if c.apibot.gate.Ready() {
		t.Fatal("the gate must stay closed until the barrier runs")
	}
	if err := c.apibot.prod.Spawn(context.Background(), apibotrt.FullKey{}); !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("spawn before the barrier = %v, want APIUpstream", err)
	}
	seen := []bool{}
	c.recover = append(c.recover, step{order: 90, name: "reconcile-probe", run: func(context.Context) error {
		seen = append(seen, c.apibot.gate.Ready())
		return nil
	}})
	c.loops = nil
	c.state.Startup.SetReady(false)
	c.start(context.Background())
	if !slices.Equal(seen, []bool{true}) {
		t.Fatalf("reconcile must see the gate already decided ready, got %v", seen)
	}
}

func TestAPIBotBarrierRecoversOnTheShadowDB(t *testing.T) {
	c := shadowCore(t, nil)
	seedAPIBot(t, c)
	if has, err := apibotrt.HasAPIBots(context.Background(), c.store); err != nil || !has {
		t.Fatalf("HasAPIBots = %v, %v", has, err)
	}
	c.state.Startup.SetReady(false)
	if err := apibotStep(t, c).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !c.apibot.gate.Ready() {
		t.Fatal("recovery over an idle API bot must open the gate")
	}
	if n := c.deny.Calls(); n != 0 {
		t.Fatalf("startup recovery reached out %d times", n)
	}
}

func TestAPIBotBarrierQuarantinesWhenStartupIsNotExclusive(t *testing.T) {
	c := shadowCore(t, nil)
	c.state.Startup.SetReady(true)
	if err := apibotStep(t, c).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.apibot.gate.Ready() {
		t.Fatal("a barrier that runs after startup is ready must quarantine")
	}
	c.state.Startup.SetReady(false)
	_ = apibotStep(t, c).run(context.Background())
	if c.apibot.gate.Ready() {
		t.Fatal("the barrier decides once per boot")
	}
}

func TestAPIBotLoopsStartUnderShadowRunAndJoin(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	names := []string{}
	keep := c.loops[:0:0]
	for _, l := range c.loops {
		if l.name == apibotRetentionLoopName || l.name == apibotSweeperLoopName {
			names = append(names, l.name)
			keep = append(keep, l)
			if knownLoops[l.name] == "" {
				t.Errorf("%s is not in knownLoops", l.name)
			}
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{apibotRetentionLoopName, apibotSweeperLoopName}) {
		t.Fatalf("apibot loops = %v", names)
	}
	c.loops = keep
	c.recover = nil
	c.start(context.Background())
	if got := c.state.Background.Unfinished(); !slices.Equal(got, names) {
		t.Fatalf("running loops = %v", got)
	}
	done := make(chan []string, 1)
	go func() { done <- c.shutdown(nil) }()
	select {
	case left := <-done:
		if len(left) != 0 {
			t.Fatalf("shutdown left %v running", left)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("apibot loops did not join within 30s")
	}
}

func TestAPIBotAdaptersReachTheRealImplementations(t *testing.T) {
	c := shadowCore(t, nil)
	bot := seedAPIBot(t, c)
	ctx := context.Background()
	c.state.Startup.SetReady(false)
	_ = apibotStep(t, c).run(ctx)
	if _, err := c.apibot.sweeper.SweepOnce(ctx); err != nil {
		t.Fatalf("sweeper on the shadow db: %v", err)
	}
	if err := c.apibot.retention.ScanOnce(ctx); err != nil {
		t.Fatalf("retention on the shadow db: %v", err)
	}
	pre := c.apibot.preflight
	claude, openai := db.Bot{ID: bot, Kind: "claude-api"}, db.Bot{Kind: "openai-api"}
	if _, why := pre.Limits(ctx, claude); why != "api_bot_disabled" {
		t.Fatalf("claude limits refusal without config = %q", why)
	}
	if _, why := pre.Limits(ctx, openai); why != "openai_not_configured" {
		t.Fatalf("openai limits refusal = %q", why)
	}
	if _, err := c.apibot.native.Start(ctx, bot, apibotrt.StartMode{Required: true}); err == nil {
		t.Fatal("native start must be refused while api_bot is disabled")
	}
	var runs int
	if err := c.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM runs WHERE bot_id=?", bot).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("a refused start must not create a run: %d, %v", runs, err)
	}
	dir := c.rt.RuntimeMeta.DataDir()
	keyPath := filepath.Join(dir, "claude-key")
	if err := os.WriteFile(keyPath, []byte("fixture-not-a-real-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cost := uint64(5_000_000)
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.ClaudeAPI.Enabled, cfg.ClaudeAPI.KeyFile = true, keyPath
		cfg.ClaudeAPI.APIBot.Enabled, cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd = true, &cost
		cfg.ClaudeAPI.APIBot.TurnTimeoutSecs = 900
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if limits, why := pre.Limits(ctx, claude); why != "" || limits.MaxTurnCostMicrousd != 5_000_000 {
		t.Fatalf("limits from the shadow config = %+v, %q", limits, why)
	}
	if limits, why := c.apibot.env.Limits(ctx, false); why != "" || limits == nil || limits.TurnTimeoutSecs != 900 {
		t.Fatalf("turn limits from the shadow config = %+v, %q", limits, why)
	}
	direct := keyfile.Store{Files: c.rt.LocalFS, Config: c.rt.ConfigReader}
	keySource := apibotrt.ConfigKeySource{
		Valid:   func(context.Context) bool { return true },
		KeyFile: func(context.Context) string { return keyPath },
		Read:    direct.ReadKey,
	}
	secret, err := keySource.Snapshot(ctx)
	if err != nil || secret.IsEmpty() {
		t.Fatalf("key source through keyfile.Store and the shadow fs: %v", err)
	}
	secret.Zero()
	before := c.deny.CallsFor("讀金鑰檔")
	secret, err = c.apibot.env.KeySource(false).Snapshot(ctx)
	if err == nil || secret != nil || c.deny.CallsFor("讀金鑰檔") != before+1 {
		t.Fatalf("shadow key source must refuse the read: %v", err)
	}
	afterKeyDenial := c.deny.Calls()
	project := db.Project{ID: "p-w4", Host: "local", Path: t.TempDir()}
	if why := pre.KeyReady(ctx, claude, project, apibotrt.StartLimits{}); why != "api_bot_workspace_unavailable" {
		t.Fatalf("local tools must stay refused in shadow mode, got %q", why)
	}
	if pre.SandboxAvailable(ctx) || pre.HostConnected(ctx, "m4p") {
		t.Fatal("shadow mode has neither a sandbox nor a registered remote host")
	}
	limits, _ := c.apibot.env.Limits(ctx, false)
	if _, err := c.apibot.env.Tools(ctx, claude, project, *limits); err == nil {
		t.Fatal("local tools must not be built without a sandbox port")
	}
	if _, err := c.apibot.env.Tools(ctx, claude, db.Project{Host: "m4p", Path: "/srv/p"}, *limits); err == nil {
		t.Fatal("remote tools must not be built for an unregistered host")
	}
	if _, _, err := c.apibot.env.ReadAttachment(ctx, "no-such-attachment"); err == nil || err.Error() != "unknown attachment" {
		t.Fatalf("attachment reader on the shadow db: %v", err)
	}
	if got := c.apibot.sweeper.Env.TurnTimeoutSecs(ctx); got != 900 {
		t.Fatalf("sweeper turn timeout from the shadow config = %d", got)
	}
	if err := c.apibot.stop.Recover(ctx, "no-such-run"); err != nil {
		t.Fatalf("recover adapter: %v", err)
	}
	var _ stop.APIBots = c.apibot.stop
	for name, why := range apibotGaps {
		if name == "" || why == "" {
			t.Fatal("every apibot gap needs a name and an owner")
		}
	}
	if n := c.deny.Calls() - afterKeyDenial; n != 0 {
		t.Fatalf("adapters reached out %d times", n)
	}
}

type apibotFakeAuthority struct {
	known, current, connected bool
}

func (a *apibotFakeAuthority) Resolve(host ports.HostID) (hostexec.HostEntry, bool) {
	return hostexec.HostEntry{Cfg: hosts.HostCfg{RemotePath: "/srv/" + host}, Generation: 7}, a.known && host == "m4p"
}

func (a *apibotFakeAuthority) IsCurrent(_ context.Context, fence ports.HostFence) (bool, error) {
	return a.current && fence.Generation == 7, nil
}

func (a *apibotFakeAuthority) ConnectedAt(fence ports.HostFence) bool {
	return a.connected && fence.Generation == 7
}

type apibotRealAuthority struct {
	*hostauth.Manager
	live      map[ports.HostFence]bool
	onResolve func()
}

func (a *apibotRealAuthority) Resolve(host ports.HostID) (hostexec.HostEntry, bool) {
	entry, ok := a.Manager.Resolve(host)
	if hook := a.onResolve; hook != nil {
		a.onResolve = nil
		hook()
	}
	return entry, ok
}

func (a *apibotRealAuthority) ConnectedAt(fence ports.HostFence) bool {
	return a.live[ports.HostFence{HostID: fence.HostID, Generation: fence.Generation}]
}

func (a *apibotRealAuthority) markLive(t *testing.T, host string) uint64 {
	t.Helper()
	entry, ok := a.Manager.Resolve(host)
	if !ok {
		t.Fatalf("%s is not registered", host)
	}
	a.live[ports.HostFence{HostID: host, Generation: entry.Generation}] = true
	return entry.Generation
}

func newAPIBotRealAuthority(t *testing.T, c *core, remotePath string) (*apibotRealAuthority, apibotSources) {
	t.Helper()
	auth := &apibotRealAuthority{Manager: hostauth.New("", hostauth.Hooks{}), live: map[ports.HostFence]bool{}}
	auth.Apply([]hosts.HostCfg{{Name: "m4p", SSH: "u@m4p", RemotePath: remotePath}})
	peers := &apibotPeers{Auth: func() apibotAuthority { return auth }}
	return auth, apibotSources{c: c, peers: peers}
}

func TestAPIBotRemoteHostRegisteredButNotConnectedIsOffline(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	auth, src := newAPIBotRealAuthority(t, c, "/srv/m4p")
	if known, connected := src.Lookup(ctx, "m4p"); !known || connected {
		t.Fatalf("a host hostauth only registered (no live connection) = known %v connected %v, want known and offline", known, connected)
	}
	auth.markLive(t, "m4p")
	if known, connected := src.Lookup(ctx, "m4p"); !known || !connected {
		t.Fatalf("after its connection of the current generation is up = %v, %v", known, connected)
	}
	src.peers.Auth = func() apibotAuthority { return nil }
	if known, connected := src.Lookup(ctx, "m4p"); known || connected {
		t.Fatalf("an authority source that hands out nothing must fail closed = %v, %v", known, connected)
	}
	src.peers.Auth = nil
	if known, connected := src.Lookup(ctx, "m4p"); known || connected {
		t.Fatalf("with peers.Auth pulled a live host must read as unknown = %v, %v", known, connected)
	}
}

func TestAPIBotRemoteHostReplacedDuringLookupKeepsOneGeneration(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	auth, src := newAPIBotRealAuthority(t, c, "/srv/old")
	oldGen := auth.markLive(t, "m4p")
	var newGen uint64
	auth.onResolve = func() {
		auth.Apply([]hosts.HostCfg{{Name: "m4p", SSH: "u@m4p", RemotePath: "/srv/new"}})
		newGen = auth.markLive(t, "m4p")
	}
	remote, ok := src.remote(ctx, "m4p")
	if !ok || newGen == 0 || newGen == oldGen {
		t.Fatalf("the replacement did not happen mid-lookup: ok=%v old=%d new=%d", ok, oldGen, newGen)
	}
	if remote.RemotePath != "/srv/old" || remote.Fence.Generation != oldGen {
		t.Fatalf("path %q with fence generation %d mixes two generations (old %d, new %d)", remote.RemotePath, remote.Fence.Generation, oldGen, newGen)
	}
	if remote.Connected() {
		t.Fatal("a superseded generation must not count as connected even though the new one is up")
	}
	fresh, ok := src.remote(ctx, "m4p")
	if !ok || fresh.RemotePath != "/srv/new" || fresh.Fence.Generation != newGen || !fresh.Connected() {
		t.Fatalf("a fresh lookup must see the new generation whole: %+v gen %d ok %v", fresh.RemotePath, fresh.Fence.Generation, ok)
	}
}

type apibotFakeMessages struct{ got []string }

func (m *apibotFakeMessages) EmitMessageAdded(_ context.Context, bot ports.BotID, msg db.Message) {
	m.got = append(m.got, bot+"/"+msg.ID)
}

func TestAPIBotPeersAreBoundToTheLifecycleRunDomain(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	peers := c.apibot.peers
	if peers.Stop == nil || peers.Stop() != c.lcRun.stop || c.lcRun.stop == nil {
		t.Fatal("peers.Stop must hand out the core's lifecycle stop.Service")
	}
	if peers.AgentMD == nil {
		t.Fatal("peers.AgentMD is unwired")
	}
	project := db.Project{ID: "p-w1a", Host: "local", Path: t.TempDir()}
	if c.rt.ConfigReader == nil {
		t.Fatal("W6 assigns rt.ConfigReader in the shadow assembly")
	}
	c.rt.ConfigReader = nil
	if md, err := c.apibot.env.AgentMD(ctx, project); !errors.Is(err, &ports.PortError{Kind: ports.PortUnavailable}) || md != "" {
		t.Fatalf("ConfigReader 未接時 agent md 要回 PortUnavailable，got %q, %v", md, err)
	}
	dir := t.TempDir()
	global, proj := filepath.Join(dir, "global.md"), filepath.Join(dir, "proj.md")
	if err := os.WriteFile(global, []byte("GLOBAL RULES"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(proj, []byte("PROJECT RULES"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.rt.ConfigReader = portstest.NewFakeConfigReader(ports.ConfigSnapshot{Agents: ports.AgentsConfig{
		InstructionsFile: global, UserTimeZone: "Asia/Tokyo", Projects: map[string][]string{"p-w1a": {proj}},
	}})
	md, err := c.apibot.env.AgentMD(ctx, project)
	g, p := strings.Index(md, "GLOBAL RULES"), strings.Index(md, "PROJECT RULES")
	if err != nil || !strings.Contains(md, "Asia/Tokyo") || g < 0 || p < 0 || g > p {
		t.Fatalf("agent md 要依序帶全域與專案文件：%q, %v", md, err)
	}
	if c.lcRun.peers.StopAPIBots == nil || c.lcRun.peers.StopAPIBots() != stop.APIBots(c.apibot.stop) {
		t.Fatal("lifecycle stop must reach the apibot runtime through peers.StopAPIBots")
	}
	if _, gap := runGaps["peers.StopAPIBots"]; gap {
		t.Error("peers.StopAPIBots is wired but still listed in runGaps")
	}
}

func TestAPIBotPeersFailClosedUntilTheirOwnersWireThem(t *testing.T) {
	c := shadowCore(t, nil)
	bot := seedAPIBot(t, c)
	ctx := context.Background()
	c.state.Startup.SetReady(false)
	_ = apibotStep(t, c).run(ctx)
	peers := c.apibot.peers
	want := []string{}
	if got := peers.missing(); !slices.Equal(got, want) {
		t.Fatalf("unwired peers = %v, want %v", got, want)
	}
	if a, ok := peers.Auth().(hostwire.Authority); !ok || a.Manager != c.hosts.auth || a.Conns != hostwire.ConnStatus(c.hosts.link) {
		t.Fatalf("peers.Auth must be the hosts wiring's authority, got %#v", peers.Auth())
	}
	peers.Stop, peers.AgentMD = nil, nil
	if stopped, err := peers.StopBotLocked(ctx, nil); stopped || !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("stop without lifecycle stop = %v, %v", stopped, err)
	}
	if res, err := c.apibot.stop.BeginStop(ctx, stop.APIRunKey{BotID: bot, RunID: "no-such-run"}, stop.APIBeginStopMode{}); !errors.Is(err, stop.APIUpstream) || res.Applied {
		t.Fatalf("begin-stop without lifecycle stop = %+v, %v", res, err)
	}
	project := db.Project{ID: "p-w4", Host: "local", Path: t.TempDir()}
	if md, err := c.apibot.env.AgentMD(ctx, project); md != "" || !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("agent md without lifecycle setup = %q, %v", md, err)
	}
	src := apibotSources{c: c, peers: peers}
	if known, connected := src.Lookup(ctx, "m4p"); known || connected {
		t.Fatal("a remote host missing from the shadow config is unknown")
	}
	events := apibotEvents{c: c, peers: peers}
	peers.Messages = nil
	events.EmitMessageAdded(ctx, bot, db.Message{ID: "m-dropped"})

	peers.AgentMD = func(_ context.Context, p db.Project) (string, error) { return "md:" + p.ID, nil }
	if md, err := c.apibot.env.AgentMD(ctx, project); err != nil || md != "md:p-w4" {
		t.Fatalf("agent md through the late-bound loader = %q, %v", md, err)
	}
	auth := &apibotFakeAuthority{}
	peers.Auth = func() apibotAuthority { return auth }
	if known, _ := src.Lookup(ctx, "m4p"); known {
		t.Fatal("a host hostauth cannot resolve must stay unknown")
	}
	auth.known = true
	if known, connected := src.Lookup(ctx, "m4p"); !known || connected {
		t.Fatalf("a registered host that is no longer current = %v, %v", known, connected)
	}
	auth.current = true
	if known, connected := src.Lookup(ctx, "m4p"); !known || connected {
		t.Fatalf("a current host without a live connection = %v, %v", known, connected)
	}
	auth.connected = true
	remote, ok := src.remote(ctx, "m4p")
	if !ok || remote.RemotePath != "/srv/m4p" || remote.Fence.Generation != 7 || !remote.Connected() {
		t.Fatalf("remote host through the late-bound authority = %+v, %v", remote, ok)
	}
	if known, _ := src.Lookup(ctx, "elsewhere"); known {
		t.Fatal("an unresolved host must stay unknown")
	}
	msgs := &apibotFakeMessages{}
	peers.Messages = func() apibotrt.MessageEmitter { return msgs }
	events.EmitMessageAdded(ctx, bot, db.Message{ID: "m-1"})
	if !slices.Equal(msgs.got, []string{bot + "/m-1"}) {
		t.Fatalf("message events through the late-bound service = %v", msgs.got)
	}
	if got := peers.missing(); !slices.Equal(got, []string{"peers.Stop"}) {
		t.Fatalf("peers still unwired = %v", got)
	}
}

func TestAPIBotEventsWaitForTheSharedSink(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	c.rt.EventSink, c.rt.TurnEvents = nil, nil
	sink := apibotSink{c}
	if _, err := sink.Emit(ctx, ports.EventEnvelope{}); !errors.Is(err, errAPIBotSinkUnwired) {
		t.Fatalf("emit without a sink = %v", err)
	}
	if err := (apibotEvents{c: c, peers: c.apibot.peers}).BotStatusChanged(ctx, "b-w4"); !errors.Is(err, errAPIBotSinkUnwired) {
		t.Fatalf("bot status without a sink = %v", err)
	}
	if sink.CurrentSeq() != 0 {
		t.Fatal("an unwired sink has no sequence")
	}
	apibotEvents{c: c, peers: c.apibot.peers}.EmitTurn(ctx, "t-unwired")
	log := portstest.NewCallLog()
	fake := portstest.NewFakeEventSink(log)
	c.rt.EventSink = fake
	if err := sink.BotStatusChanged(ctx, "b-w4"); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Emit(ctx, ports.EventEnvelope{}); err != nil {
		t.Fatal(err)
	}
	if sink.CurrentSeq() != fake.CurrentSeq() || fake.CurrentSeq() == 0 {
		t.Fatalf("the adapter must read the shared sink: %d vs %d", sink.CurrentSeq(), fake.CurrentSeq())
	}
}
