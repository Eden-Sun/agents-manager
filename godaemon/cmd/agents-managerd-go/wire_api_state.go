package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/botstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimeoverlay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/idlesleep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo/turbostate"
)

type apiStateInputs struct {
	Hosts        func(ctx context.Context) (any, error)
	GitHub       func(ctx context.Context, projectID string) any
	RestartBatch func() (string, bool)
	CLIUpdates   func(ctx context.Context) any
	UpdateChains func(ctx context.Context) any
	CodexReset   func(ctx context.Context) any
	HerdrUpdates func(ctx context.Context) any
	DeployWait   func(ctx context.Context) any
}

type apiStateGap struct{ source, owner string }

type apiStateSources struct{ c *core }

var (
	_ stateview.Sources        = apiStateSources{}
	_ stateview.BaselineSource = apiStateSources{}
)

func (s apiStateSources) missing() []apiStateGap {
	c, in := s.c, s.c.api.state
	peers := c.lcRun.peers
	_, hitsErr := c.lcErr.hits.deps()
	var gaps []apiStateGap
	for _, e := range []struct {
		open   bool
		source string
		owner  string
	}{
		{c.hosts.cfg == nil, "config", "hosts：config.Store"},
		{in.Hosts == nil, "hosts", "hosts：apiStateInputs.Hosts"},
		{in.RestartBatch == nil, "restart_batch", "host：apiStateInputs.RestartBatch"},
		{in.CLIUpdates == nil, "cli_updates", "host：apiStateInputs.CLIUpdates"},
		{in.UpdateChains == nil, "update_chains", "host：apiStateInputs.UpdateChains"},
		{c.events.runtime == nil, "default_connected", "misc #2526：default session 的訂閱還沒建，沒有人寫 DefaultConnected"},
		{hitsErr != nil, "limit_hit", "lifecycle turnerr：c.lcErr.hits（LimitHitsForBots）需要 quota store 與 quota ids"},
		{c.lcRun.counts == nil, "run.background_jobs", "life：c.lcRun.counts"},
		{c.lcTurn.ledger == nil, "run.cache", "life：c.lcTurn.ledger"},
		{peers == nil || peers.ComposerWarning == nil, "run.composer_warning", "life：runwire.Peers.ComposerWarning 沒有人接"},
		{peers == nil || peers.AgyWaiting == nil, "run.agy_waiting", "life：runwire.Peers.AgyWaiting 沒有人接"},
		{peers == nil || peers.HookDetails == nil, "run.hook_details", "life：runwire.Peers.HookDetails 沒有人接"},
		{peers == nil || peers.BlockedReason == nil, "run.blocked_reason", "life：runwire.Peers.BlockedReason 沒有人接"},
		{peers == nil || peers.PromptSuggestion == nil, "run.prompt_suggestion", "life：runwire.Peers.PromptSuggestion 沒有人接"},
		{peers == nil || peers.Compacting == nil, "run.compacting_since", "life：runwire.Peers.Compacting 沒有人接"},
		{peers == nil || peers.TurnErrorKind == nil, "run.turn_error_kind", "life：runwire.Peers.TurnErrorKind 沒有人接"},
		{in.GitHub == nil, "github", "proj（#2564 P9）：github.Detector 單一實例"},
		{in.CodexReset == nil, "codex_reset", "misc：wireCodexReset 沒有指派 CodexReset"},
		{in.HerdrUpdates == nil, "herdr_updates", "sup（#2564 S4，go/s1-sup-herdrmaint）：Go 沒有實作 herdr_upgrade"},
		{in.DeployWait == nil, "deploy_wait", "sup（#2564 S2，go/s1-sup-deploy）：Go 沒有實作 deploy_wait"},
	} {
		if e.open {
			gaps = append(gaps, apiStateGap{source: e.source, owner: e.owner})
		}
	}
	return gaps
}

func (s apiStateSources) refuse() error {
	gaps := s.missing()
	if len(gaps) == 0 {
		return nil
	}
	if len(gaps) == 1 {
		switch gaps[0].source {
		case "config", "hosts", "restart_batch", "cli_updates", "update_chains", "github":
			return apiPortMissing(gaps[0].source)
		}
	}
	names := make([]string, 0, len(gaps))
	for _, g := range gaps {
		names = append(names, g.source)
	}
	return apiPortMissing("stateview.Sources: " + strings.Join(names, ", "))
}

type apiStateRequest struct {
	apiStateSources
	refused error
	flags   *requestSendNowFlags
}

var _ stateview.RequestScoper = apiStateSources{}

func (s apiStateSources) ForRequest(context.Context) stateview.Sources {
	return apiStateRequest{apiStateSources: s, refused: s.refuse(), flags: &requestSendNowFlags{src: apiSendNowFlags(s)}}
}

func (r apiStateRequest) Config(context.Context) (stateview.Config, error) {
	if r.refused != nil {
		return stateview.Config{}, r.refused
	}
	return r.config()
}

func (r apiStateRequest) RunValue(ctx context.Context, bot db.Bot, run *db.Run, last *cacheclock.LastTurn) (any, error) {
	if r.refused != nil {
		return nil, r.refused
	}
	return r.runValue(ctx, r.flags, bot, run, last), nil
}

func (r apiStateRequest) Top(ctx context.Context) (stateview.Top, error) {
	if r.refused != nil {
		return stateview.Top{}, r.refused
	}
	return r.top(ctx)
}

type requestSendNowFlags struct {
	src        botstatus.SendNowFlags
	once       sync.Once
	codex, agy bool
}

func (f *requestSendNowFlags) SendNowFlags(ctx context.Context) (bool, bool) {
	f.once.Do(func() { f.codex, f.agy = f.src.SendNowFlags(ctx) })
	return f.codex, f.agy
}

func (s apiStateSources) Config(context.Context) (stateview.Config, error) {
	if err := s.refuse(); err != nil {
		return stateview.Config{}, err
	}
	return s.config()
}

func (s apiStateSources) config() (stateview.Config, error) {
	cfg, err := s.c.hosts.cfg.Get()
	if err != nil {
		return stateview.Config{}, err
	}
	requests := map[string]string{}
	auto := map[string]*bool{}
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			if b.ID == nil {
				continue
			}
			if b.CreateRequestID != nil {
				requests[*b.ID] = *b.CreateRequestID
			}
			if _, seen := auto[*b.ID]; !seen {
				auto[*b.ID] = b.AutoLowPriority
			}
		}
	}
	return stateview.Config{
		CreateRequestIDs: requests,
		AutoLowPriority:  func(botID string, role *string) bool { return lowpriority.AutoEnabled(auto[botID], role) },
		Identities:       identitiesJSON(cfg.Identities),
	}, nil
}

func identitiesJSON(list []config.IdentityCfg) []any {
	out := make([]any, 0, len(list))
	for _, id := range list {
		env := map[string]string{}
		for k, v := range id.Env {
			env[k] = v
		}
		v := map[string]any{"name": id.Name, "kind": id.Kind, "env": env, "args": append([]string{}, id.Args...)}
		if id.Host != "" {
			v["host"] = id.Host
		}
		out = append(out, v)
	}
	return out
}

func (s apiStateSources) Baseline(context.Context) (stateview.BaselineConfig, error) {
	if s.c.hosts.cfg == nil {
		return stateview.BaselineConfig{}, apiPortMissing("stateview.BaselineSource")
	}
	cfg, err := s.c.hosts.cfg.Get()
	if err != nil {
		return stateview.BaselineConfig{}, err
	}
	out := stateview.BaselineConfig{Hosts: make([]string, 0, len(cfg.Hosts)), Sync: make(map[string]string, len(cfg.HostBaseline.Sync))}
	for _, h := range cfg.Hosts {
		out.Hosts = append(out.Hosts, h.Name)
	}
	for host, mode := range cfg.HostBaseline.Sync {
		switch mode {
		case config.HostBaselineAuto:
			out.Sync[host] = "auto"
		case config.HostBaselineAsk:
			out.Sync[host] = "ask"
		case config.HostBaselineOff, config.HostBaselineInvalid:
			out.Sync[host] = "off"
		}
	}
	return out, nil
}

func (s apiStateSources) Connected() bool {
	d := s.c.rt.DaemonConnection
	return d != nil && d.DaemonConnected()
}

func (s apiStateSources) Asleep(ctx context.Context) map[string]stateview.SleepMarker {
	out := map[string]stateview.SleepMarker{}
	for id, m := range idlesleep.AllAsleep(ctx, s.c.store) {
		out[id] = stateview.SleepMarker{At: m.Since, Minutes: m.IdleMinutes}
	}
	return out
}

func (s apiStateSources) Previews(ctx context.Context) (map[string]any, error) {
	rows, err := preview.StateMap(ctx, s.c.store)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(rows))
	for id, v := range rows {
		out[id] = v
	}
	return out, nil
}

func (s apiStateSources) LimitHits(ctx context.Context, bots []db.Bot) map[string]quota.LimitHit {
	out := map[string]quota.LimitHit{}
	if len(bots) == 0 {
		return out
	}
	hits, err := s.c.lcErr.hits.LimitHitsForBots(ctx, bots)
	if err != nil {
		slog.Debug("cannot tell whether these bots have hit their limit; no limit hits in the snapshot", "error", err)
		return out
	}
	if len(hits) != len(bots) {
		slog.Warn("limit hit list does not match the bots; no limit hits in the snapshot", "bots", len(bots), "hits", len(hits))
		return out
	}
	for i, hit := range hits {
		if hit != nil {
			out[bots[i].ID] = *hit
		}
	}
	return out
}

func (s apiStateSources) StaleHosts() map[string]bool {
	out := map[string]bool{}
	for host := range s.c.sup.w.Incidents.RemoteShimStaleSnapshot() {
		out[host] = true
	}
	return out
}

type shimVerdict struct {
	size    int64
	modTime time.Time
	stale   bool
}

var localShimVerdicts sync.Map

func (s apiStateSources) LocalShimStale(botID string, hasRun bool) bool {
	dir, err := s.c.rt.RuntimeMeta.BotDir(botID)
	if err != nil {
		return hasRun
	}
	ctx, path := s.c.lifetime(), filepath.Join(dir, "bin", "herdr")
	st, statErr := s.c.rt.LocalFS.Stat(ctx, path)
	if statErr != nil {
		localShimVerdicts.Delete(path)
		if !hasRun {
			return false
		}
	} else if v, ok := localShimVerdicts.Load(path); ok {
		if v := v.(shimVerdict); v.size == st.Size() && v.modTime.Equal(st.ModTime()) {
			return v.stale
		}
	}
	body, err := s.c.rt.LocalFS.ReadFile(ctx, path, 0)
	stale := err != nil || string(body) != herdrshim.HerdrShim()
	if statErr == nil && err == nil {
		localShimVerdicts.Store(path, shimVerdict{size: st.Size(), modTime: st.ModTime(), stale: stale})
	}
	return stale
}

func (s apiStateSources) BotConnected(ctx context.Context, bot db.Bot, host string) bool {
	hosts, sessions := s.c.rt.HostRuntime, s.c.hosts.sessions
	if hosts == nil || sessions.Ready() != nil {
		return false
	}
	session, ok := sessions.SessionForBot(bot, host)
	if !ok {
		return false
	}
	return botstatus.ConnectedIn(ctx, hosts, session, host)
}

func (s apiStateSources) Turbo(ctx context.Context, bot db.Bot, run *db.Run) (any, any) {
	return s.c.turboView(ctx, bot, run)
}

func (s apiStateSources) RunValue(ctx context.Context, bot db.Bot, run *db.Run, last *cacheclock.LastTurn) (any, error) {
	if err := s.refuse(); err != nil {
		return nil, err
	}
	return s.runValue(ctx, apiSendNowFlags(s), bot, run, last), nil
}

func (s apiStateSources) runValue(ctx context.Context, flags botstatus.SendNowFlags, bot db.Bot, run *db.Run, last *cacheclock.LastTurn) any {
	return botstatus.RunValue(ctx, botstatus.Deps{
		Counts:     s.c.lcRun.counts,
		Overlay:    s.c.lcRun.run.Overlay,
		CacheClock: s.c.lcTurn.ledger,
		Clock:      s.c.rt.Clock,
		Flags:      flags,
	}, bot, run, last)
}

type apiSendNowFlags struct{ c *core }

func (f apiSendNowFlags) SendNowFlags(context.Context) (codexInstantInterrupt, agySendNowSteer bool) {
	cfg, err := f.c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("cannot read the settings; send-now is reported as unsupported", "error", err)
		return false, false
	}
	return cfg.Codex.InstantInterrupt, cfg.Agy.SendNowSteer
}

func (s apiStateSources) PolicyRevNow(ctx context.Context, bot db.Bot, rolePolicy map[string]any, isShare bool) (string, bool) {
	decision, err := turbostate.Resolve(ctx, s.c.conn, bot)
	var rev string
	if err == nil {
		rev, err = runtimeoverlay.PolicyRevNow(bot, rolePolicy, isShare, decision)
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", false
		}
		slog.Warn("cannot compute the runtime policy revision; drift is not reported", "bot", bot.ID, "error", err)
		return "", false
	}
	return rev, true
}

func (s apiStateSources) LaunchStale(bot db.Bot, run db.Run) bool { return launchrev.IsStale(bot, run) }

func (s apiStateSources) Deferred(botID string) bool {
	return s.c.lcSend.send.Deferred.IsDeferred(botID)
}

func (s apiStateSources) LowPriority(botID string) any {
	st := lowpriority.StateOf(botID)
	var until any
	if st.Until != nil {
		until = *st.Until
	}
	return map[string]any{"active": st.ActiveAt(db.Now()), "until": until, "waiting": st.Waiting, "exhausted": st.Exhausted}
}

func (s apiStateSources) ClusterNames(projectID string, bots []db.Bot, runs map[string]db.Run) map[string]string {
	return expertcluster.NamesByBot(expertcluster.ClustersOf(bots, runs, projectID))
}

func (s apiStateSources) GitHub(ctx context.Context, projectID string) any {
	if f := s.c.api.state.GitHub; f != nil {
		return f(ctx, projectID)
	}
	return nil
}

func (s apiStateSources) Top(ctx context.Context) (stateview.Top, error) {
	if err := s.refuse(); err != nil {
		return stateview.Top{}, err
	}
	return s.top(ctx)
}

func (s apiStateSources) top(ctx context.Context) (stateview.Top, error) {
	in := s.c.api.state
	hosts, err := in.Hosts(ctx)
	if err != nil {
		return stateview.Top{}, err
	}
	var batch any
	if id, running := in.RestartBatch(); running {
		batch = id
	}
	return stateview.Top{
		DaemonSeq:        s.c.bus.CurrentSeq(),
		RestartBatch:     batch,
		CLIUpdates:       in.CLIUpdates(ctx),
		UpdateChains:     in.UpdateChains(ctx),
		CodexReset:       in.CodexReset(ctx),
		HerdrUpdates:     in.HerdrUpdates(ctx),
		DeployWait:       in.DeployWait(ctx),
		DefaultConnected: s.c.lcRun.run.DefaultConnected.Get(),
		HerdrSession:     s.c.events.in.MainSession(),
		Hosts:            hosts,
	}, nil
}
