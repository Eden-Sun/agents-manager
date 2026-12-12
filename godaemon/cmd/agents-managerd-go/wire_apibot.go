package main

import (
	"context"
	"log/slog"

	apimisc "github.com/Eden-Sun/agents-manager/godaemon/internal/api/misc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/preflight"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/turnenv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	apibotBarrierOrder      = 20
	apibotBarrierStep       = "apibot-startup-barrier"
	apibotRetentionLoopName = "apibot-retention"
	apibotSweeperLoopName   = "apibot-sweeper"
)

var apibotGaps = map[string]string{
	"peers.Messages": "W1D #2529：messages.Service；未接前 message_added 不送",
	"peers.Auth":     "W6 #2525：hostauth.Manager（Resolve／IsCurrent）＋hosts/mgr 的實際連線狀態（ConnectedAt：該世代的 run 已連線）；未接前遠端專案一律視為未登記",
	"config":         "W6 #2525：config shadow store 進 core 後改讀 store；現在每次讀 shadow 目錄的 config.toml",
	"sandbox":        "shadow 的 HostExec 是 denyPort，沒有 SandboxExecPort：本機工具與沙箱偵測一律拒絕",
	"web defaults":   "#2534／#2510：config 的 projects[].bots 沒有 web_search／web_fetch，預設一律 false",
	"events":         "W8 #2526：c.rt.EventSink／TurnEvents 接上前，事件一律回 unavailable、只記 warn",
	"native prompt":  "#2547：api_native_prompt 受理路徑，commit 後呼叫 c.apibot.prod.SpawnNative",
}

type apibotAuthority interface {
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	ConnectedAt(fence ports.HostFence) bool
}

type apibotPeers struct {
	Stop     func() *stop.Service
	AgentMD  func(ctx context.Context, project db.Project) (string, error)
	Messages func() apibotrt.MessageEmitter
	Auth     func() apibotAuthority
}

func (p *apibotPeers) missing() []string {
	var out []string
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"peers.Stop", p.Stop != nil},
		{"peers.AgentMD", p.AgentMD != nil},
		{"peers.Messages", p.Messages != nil},
		{"peers.Auth", p.Auth != nil},
	} {
		if !f.set {
			out = append(out, f.name)
		}
	}
	return out
}

func (p *apibotPeers) stopService() *stop.Service {
	if p.Stop == nil {
		return nil
	}
	return p.Stop()
}

func (p *apibotPeers) StopBotLocked(ctx context.Context, guard ports.BotLockGuard) (bool, error) {
	svc := p.stopService()
	if svc == nil {
		return false, stop.APIUpstream
	}
	return svc.StopBotLocked(ctx, guard)
}

func (p *apibotPeers) beginStop(ctx context.Context, key stop.APIRunKey, mode stop.APIBeginStopMode, shutdown <-chan struct{}) (stop.APIBeginStopResult, error) {
	svc := p.stopService()
	if svc == nil {
		return stop.APIBeginStopResult{}, stop.APIUpstream
	}
	return svc.APIBeginStopTransaction(ctx, key, mode, shutdown)
}

type apibotWiring struct {
	peers     *apibotPeers
	gate      *apibotrt.StartupGate
	runtime   *apibotrt.Runtime
	recovery  *apibotrt.Recovery
	env       *turnenv.Env
	preflight *preflight.Preflight
	prod      *apibotrt.Production
	native    *apibotrt.Native
	sweeper   *runner.Sweeper
	retention *apibotrt.Retention
	stop      *apibotrt.APIBots
}

func wireAPIBot(c *core) error {
	gate := apibotrt.NewStartupGate()
	rt := apibotrt.New(apibotrt.Config{Store: c.store, Shutdown: c.lifetime(), Gate: gate})
	peers := &apibotPeers{}
	src := apibotSources{c: c, peers: peers}
	keys := keyfile.Store{Files: c.rt.LocalFS}
	env, err := turnenv.New(turnenv.Deps{
		Config:        src.config,
		ReadKey:       keys.ReadKey,
		AgentMD:       src.agentMD,
		Attachment:    src.attachment,
		SandboxReady:  src.SandboxInstalled,
		Sandbox:       src,
		Exec:          c.rt.HostExec,
		Remote:        src.remote,
		BotWebDefault: botWebDefault,
	})
	if err != nil {
		return err
	}
	pre, err := preflight.New(preflight.Deps{Config: src.config, ReadKey: keys.ReadKey, Files: c.rt.LocalFS, Hosts: src, Sandbox: src})
	if err != nil {
		return err
	}
	prod, err := apibotrt.NewProduction(apibotrt.ProductionDeps{
		Runtime: rt, Store: c.store, Clock: c.rt.Clock, HTTP: c.deny, Events: apibotEvents{c: c, peers: peers}, Sink: apibotSink{c}, Env: env,
	})
	if err != nil {
		return err
	}
	native, err := apibotrt.NewNative(apibotrt.NativeDeps{
		Runtime: rt, Store: c.store, Locks: c.rt.BotLock, Stopper: peers, Preflight: pre,
	})
	if err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, native.Close)
	recovery := &apibotrt.Recovery{Runtime: rt, Store: c.store, StartupReady: c.state.Startup.IsReady}
	c.apibot = apibotWiring{
		peers:     peers,
		gate:      gate,
		runtime:   rt,
		recovery:  recovery,
		env:       env,
		preflight: pre,
		prod:      prod,
		native:    native,
		sweeper:   &runner.Sweeper{Store: c.store, Env: apibotrt.SweeperEnv{Runtime: rt, TurnTimeout: src.turnTimeout}, Clock: c.rt.Clock},
		retention: &apibotrt.Retention{Runtime: rt, Store: c.store, Locks: c.rt.BotLock, Clock: c.rt.Clock},
		stop: &apibotrt.APIBots{Runtime: rt, BeginTx: peers.beginStop, Recover: func(ctx context.Context, run ports.RunID) error {
			_, err := db.APIBotRecoverUnknown(ctx, c.store, run)
			return err
		}},
	}
	peers.Stop = func() *stop.Service { return c.lcRun.stop }
	peers.AgentMD = func(ctx context.Context, project db.Project) (string, error) {
		if c.lcRun.run == nil {
			return "", stop.APIUpstream
		}
		md, err := c.lcRun.run.Setup.LoadAgentMD(ctx, project, nil)
		return md.Text, err
	}
	if c.lcRun.peers != nil {
		c.lcRun.peers.StopAPIBots = func() stop.APIBots { return c.apibot.stop }
	}
	steps := apibotrt.RecoverySteps{
		Recovery: recovery,
		Bots:     func(ctx context.Context) (bool, error) { return apibotrt.HasAPIBots(ctx, c.store) },
		Shutdown: rt.ShuttingDown,
	}
	c.recover = append(c.recover, step{order: apibotBarrierOrder, name: apibotBarrierStep, run: func(ctx context.Context) error {
		gate.Barrier(ctx, steps)
		return nil
	}})
	c.loops = append(c.loops,
		loop{name: apibotRetentionLoopName, run: c.apibot.retention.Loop},
		loop{name: apibotSweeperLoopName, run: c.apibot.sweeper.Loop},
	)
	return nil
}

type apibotEvents struct {
	c     *core
	peers *apibotPeers
}

func (e apibotEvents) EmitMessageAdded(ctx context.Context, bot string, m db.Message) {
	if get := e.peers.Messages; get != nil {
		if svc := get(); svc != nil {
			svc.EmitMessageAdded(ctx, bot, m)
			return
		}
	}
	slog.Warn("API bot message event dropped: messages service is not wired", "bot", bot, "message", m.ID)
}

func (e apibotEvents) EmitTurn(ctx context.Context, turnID string) {
	turns := e.c.rt.TurnEvents
	if turns == nil || turns.TurnChanged(ctx, turnID) != nil {
		slog.Warn("turn event not emitted", "turn", turnID, "error_code", "api_turn_event")
	}
}

func (e apibotEvents) BotStatusChanged(ctx context.Context, bot string) error {
	return apibotSink{e.c}.BotStatusChanged(ctx, bot)
}

var errAPIBotSinkUnwired = ports.NewPortError(ports.PortUnavailable, "event sink is not wired")

type apibotSink struct{ c *core }

func (apibotSink) PortMode() ports.Mode { return ports.ModeReplay }

func (s apibotSink) Emit(ctx context.Context, event ports.EventEnvelope) (ports.EventSeq, error) {
	if s.c.rt.EventSink == nil {
		return 0, errAPIBotSinkUnwired
	}
	return s.c.rt.EventSink.Emit(ctx, event)
}

func (s apibotSink) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	if s.c.rt.EventSink == nil {
		return errAPIBotSinkUnwired
	}
	return s.c.rt.EventSink.BotStatusChanged(ctx, bot)
}

func (s apibotSink) CurrentSeq() ports.EventSeq {
	if s.c.rt.EventSink == nil {
		return 0
	}
	return s.c.rt.EventSink.CurrentSeq()
}

type apibotSources struct {
	c     *core
	peers *apibotPeers
}

func (apibotSources) PortMode() ports.Mode { return ports.ModeReplay }

func (s apibotSources) config(context.Context) (config.Config, error) {
	return config.Load(s.c.rt.RuntimeMeta.DataDir())
}

func (s apibotSources) turnTimeout(ctx context.Context) uint64 {
	cfg, err := s.config(ctx)
	if err != nil {
		return config.DefaultAPIBotCfg().TurnTimeoutSecs
	}
	return cfg.ClaudeAPI.APIBot.TurnTimeoutSecs
}

func (s apibotSources) agentMD(ctx context.Context, project db.Project) (string, error) {
	if s.peers.AgentMD == nil {
		return "", stop.APIUpstream
	}
	return s.peers.AgentMD(ctx, project)
}

func (s apibotSources) attachment(ctx context.Context, id string) (string, []byte, error) {
	return apimisc.ReadAttachment(ctx, s.c.conn, s.c.rt.RuntimeMeta.DataDir(), id)
}

func (s apibotSources) remote(_ context.Context, host string) (turnenv.RemoteHost, bool) {
	if s.peers.Auth == nil {
		return turnenv.RemoteHost{}, false
	}
	auth := s.peers.Auth()
	if auth == nil {
		return turnenv.RemoteHost{}, false
	}
	entry, ok := auth.Resolve(host)
	if !ok {
		return turnenv.RemoteHost{}, false
	}
	pinned := ports.HostFence{HostID: host, Generation: entry.Generation}
	return turnenv.RemoteHost{Fence: pinned, RemotePath: entry.Cfg.RemotePath, Connected: func() bool {
		current, err := auth.IsCurrent(s.c.lifetime(), pinned)
		return err == nil && current && auth.ConnectedAt(pinned)
	}}, true
}

func (s apibotSources) Lookup(ctx context.Context, host string) (known, connected bool) {
	remote, ok := s.remote(ctx, host)
	return ok, ok && remote.Connected()
}

func (s apibotSources) SandboxInstalled() bool {
	probe, ok := s.c.rt.HostExec.(preflight.Sandbox)
	return ok && probe.SandboxInstalled()
}

func (s apibotSources) SandboxUserNamespace(ctx context.Context) bool {
	probe, ok := s.c.rt.HostExec.(preflight.Sandbox)
	return ok && probe.SandboxUserNamespace(ctx)
}

func (s apibotSources) ExecSandboxed(ctx context.Context, spec ports.SandboxSpec) (ports.ExecResult, error) {
	if port, ok := s.c.rt.HostExec.(ports.SandboxExecPort); ok {
		return port.ExecSandboxed(ctx, spec)
	}
	return ports.ExecResult{}, ports.NewPortError(ports.PortUnavailable, "bash isolation unavailable")
}

func botWebDefault(cfg config.Config, bot db.Bot) (bool, bool) {
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			if (b.ID != nil && *b.ID == bot.ID) || b.Name == bot.Name {
				return b.WebSearch, b.WebFetch
			}
		}
	}
	return false, false
}
