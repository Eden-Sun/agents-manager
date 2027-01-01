package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	creditExpiryLoopName = "reset-credit-expiry"
	weekRatioLoopName    = "quota-week-ratio"
	grokDefaultAccount   = "@default"
	quotaCodexLoopName   = "quota-codex-poller"
	quotaClaudeLoopName  = "quota-claude-poller"
	quotaGrokLoopName    = "quota-grok-poller"
	quotaAgyLoopName     = "quota-agy-poller"

	stepNoFiveHour = 40
	stepQuotaCache = 50

	sqlLiveIdentities = `SELECT DISTINCT ident FROM (
           SELECT CASE WHEN r.runtime_identity IS NULL THEN b.identity ELSE r.runtime_identity END AS ident
             FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id
            WHERE r.state IN ('starting','running','stopping') AND p.host=? AND b.deleted_at IS NULL)
          WHERE ident IS NOT NULL AND TRIM(ident)<>''`
	sqlDisabledIdentities = "SELECT identity FROM identity_prefs WHERE host=? AND kind=? AND disabled=1"

	daemonTagMaxBytes = 4096
)

func coreRunnersPeers(c *core) runnersPeers {
	return runnersPeers{
		quotaIDs:   tools.QuotaIdentities{Cache: c.hosts.tools, Config: c.configIdentities},
		quotaHosts: runwire.QuotaHosts{Fences: c.hosts.auth},
		quotaPush:  runnersPush{c},
		judgeNoter: c.lcPoll.judge,
	}
}

type quotaRun struct {
	c       *core
	cfgMu   sync.Mutex
	lastCfg config.QuotaCfg
	tagMu   sync.Mutex
	locks   *rq.HostProbeLocks
	grok    *rq.Backoff
	marked  rq.MarkedPane
	claude  *rq.ClaudeProbeState
	errors  *quotaagy.ProbeErrors
	expiry  *rq.LoginExpiry
	live    *live.Runtime
}

func (q *quotaRun) quotaCfg(ctx context.Context) config.QuotaCfg {
	q.cfgMu.Lock()
	defer q.cfgMu.Unlock()
	cfg, err := q.c.hosts.cfg.Fresh(ctx)
	if err != nil {
		slog.Warn("quota config unreadable; keeping the last rules", "error", err)
		return q.lastCfg
	}
	q.lastCfg = cfg.Quota
	return cfg.Quota
}

func (q *quotaRun) writeTools(ctx context.Context, host string, fence ports.HostFence, fn func(*tools.HostTools) bool) bool {
	return q.c.hosts.tools.Update(ctx, q.c.hosts.auth, host, fence, fn)
}

func (q *quotaRun) isCurrent(ctx context.Context, fence ports.HostFence) bool {
	ok, err := q.c.hosts.auth.IsCurrent(ctx, fence)
	return err == nil && ok
}

func (q *quotaRun) detect(ctx context.Context, host string) error {
	fence, err := q.c.hosts.auth.Fence(ctx, host)
	if err != nil {
		return err
	}
	if fence == nil {
		return fmt.Errorf("unknown host `%s`", host)
	}
	_, err = q.c.hostSvc.baseline.DetectTools(ctx, host, *fence)
	return err
}

func (q *quotaRun) identities(_ context.Context, host string) []tools.Identity {
	seen, known := q.c.hosts.tools.Snapshot(host)
	return tools.IdentitiesForHost(q.c.configIdentities(), host, seen.ShellIdentities, known)
}

func (q *quotaRun) names(ctx context.Context, stmt string, args ...any) ([]string, error) {
	var out []string
	err := q.c.store.Read(func(conn db.CoreConn) error {
		rows, err := conn.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(db.StrictDests(&name)...); err != nil {
				return err
			}
			out = append(out, name)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (q *quotaRun) disabled(kind string) func(context.Context, string) []string {
	return func(ctx context.Context, host string) []string {
		out, _ := q.names(ctx, sqlDisabledIdentities, host, kind)
		return out
	}
}

func (q *quotaRun) liveIdentities(ctx context.Context, host string) map[string]struct{} {
	names, _ := q.names(ctx, sqlLiveIdentities, host)
	out := make(map[string]struct{}, len(names))
	for _, n := range names {
		out[n] = struct{}{}
	}
	return out
}

func (q *quotaRun) unnamedClaude(ctx context.Context, host string) bool {
	running := false
	if err := q.c.store.Read(func(conn db.CoreConn) error {
		running = rq.UnnamedClaudeRunning(ctx, conn, host)
		return nil
	}); err != nil {
		return false
	}
	return running
}

func validDaemonTag(s string) bool {
	if len(s) < 4 || len(s) > 32 {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	})
}

func (q *quotaRun) daemonTag(ctx context.Context) string {
	q.tagMu.Lock()
	defer q.tagMu.Unlock()
	path := filepath.Join(q.c.dataRoot(), "daemon-tag")
	if raw, err := q.c.rt.LocalFS.ReadFile(ctx, path, daemonTagMaxBytes); err == nil {
		if tag := strings.TrimSpace(string(raw)); validDaemonTag(tag) {
			return tag
		}
	}
	id := []byte(strings.ToLower(db.NewULID()))
	slices.Reverse(id)
	tag := string(id[:8])
	if err := q.c.rt.LocalFS.WriteFileAtomic(ctx, path, []byte(tag), 0o644); err != nil {
		slog.Warn("could not persist the daemon tag; probe leftovers from this run may be left behind after a restart", "path", path, "error", err)
	}
	return tag
}

func (q *quotaRun) ProbeTag(ctx context.Context, host string) (string, bool) {
	shared, err := q.c.sharedHost(host)
	if err != nil {
		slog.Warn("shared host flag unreadable; tagging the probe workspace", "host", host, "error", err)
		return q.daemonTag(ctx), true
	}
	if !shared {
		return "", false
	}
	return q.daemonTag(ctx), true
}

func (q *quotaRun) RemoteSession(ctx context.Context, host string, fence ports.HostFence) (ports.SessionID, error) {
	session, ok := q.c.hosts.sessions.SessionForHost(host)
	if !ok || !q.isCurrent(ctx, fence) {
		return "", fmt.Errorf("host `%s` has no Herdr session configured", host)
	}
	if up, err := q.c.rt.HostRuntime.IsConnected(ctx, fence, session); err != nil || !up {
		return "", fmt.Errorf("host `%s` is not connected", host)
	}
	return session, nil
}

func (q *quotaRun) label(ctx context.Context, host, base string) string {
	if tag, ok := q.ProbeTag(ctx, host); ok {
		return hosts.TaggedLabel(base, tag)
	}
	return base
}

func (q *quotaRun) EmitHostChanged(ctx context.Context, fence ports.HostFence) bool {
	return q.c.hosts.changes.Publish(ctx, fence)
}

func (q *quotaRun) hostChanged(ctx context.Context, fence ports.HostFence) {
	q.c.hosts.changes.HostChanged(ctx, fence)
}

func (q *quotaRun) BotChanged(ctx context.Context, bot string) {
	q.c.runnerEmit(ctx, "bot_changed", map[string]any{"bot_id": bot})
}

func (q *quotaRun) BotStatus(ctx context.Context, bot string) { liveIO{q.c}.emitStatus(ctx, bot) }

func (q *quotaRun) recordIdentity(ctx context.Context, host, name string, fence ports.HostFence, loggedIn *bool, account, plan *string) bool {
	became := false
	changed := q.writeTools(ctx, host, fence, func(ht *tools.HostTools) bool {
		got := tools.RecordIdentityLogin(ht, name, loggedIn, account, plan, db.Now())
		became = got.BecameLoggedIn
		return got.Changed
	})
	if clearPrompt := q.c.hosts.recheck.ClearPrompt; became && clearPrompt != nil {
		clearPrompt(host, name)
	}
	return changed
}

func (q *quotaRun) recordClaude(ctx context.Context, host, name string, o rq.ClaudeProbeOutcome, fence ports.HostFence) bool {
	login := q.recordIdentity(ctx, host, name, fence, o.LoggedIn, o.Email, o.Plan)
	expiry := q.writeTools(ctx, host, fence, func(ht *tools.HostTools) bool {
		return tools.RecordIdentityLoginExpiry(ht, name, o.ExpirySet, o.ExpiresAt)
	})
	return login || expiry
}

func (q *quotaRun) setToolLoggedIn(ctx context.Context, host, kind string, fence ports.HostFence, loggedIn bool) bool {
	return q.writeTools(ctx, host, fence, func(ht *tools.HostTools) bool {
		t, ok := ht.Tools[kind]
		if !ok || !t.Installed || (t.LoggedIn != nil && *t.LoggedIn == loggedIn) {
			return false
		}
		t.LoggedIn = &loggedIn
		ht.Tools[kind] = t
		return true
	})
}

func (q *quotaRun) setAgyLoggedIn(ctx context.Context, host string, fence ports.HostFence, loggedIn bool) bool {
	changed := q.setToolLoggedIn(ctx, host, "agy", fence, loggedIn)
	if changed && loggedIn {
		runnersPush{q.c}.clearAuth(host, "agy", "")
	}
	return changed
}

func (q *quotaRun) markGrokLoggedOut(host string) {
	ctx := q.c.lifetime()
	fence, err := q.c.hosts.auth.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	q.setToolLoggedIn(ctx, host, "grok", *fence, false)
}

func (q *quotaRun) claudeDirs(ctx context.Context, host, home string) map[string]string {
	dirs := map[string]string{"cc0": home + "/.claude"}
	for _, idn := range q.identities(ctx, host) {
		if idn.Kind != "claude" {
			continue
		}
		dir := home + "/.claude"
		if v, ok := idn.Env["CLAUDE_CONFIG_DIR"]; ok {
			dir = config.ExpandHome(v, home)
		}
		dirs[idn.Name] = dir
	}
	return dirs
}

func (q *quotaRun) detectedExpiries(host string) map[string]int64 {
	out := map[string]int64{}
	ht, _ := q.c.hosts.tools.Snapshot(host)
	for name, i := range ht.Identities {
		if i.Kind == "claude" && i.LoginExpiresAt != nil {
			out[name] = *i.LoginExpiresAt
		}
	}
	return out
}

func (q *quotaRun) readCodexPane(ctx context.Context, fence ports.HostFence, pane string) (string, error) {
	session, ok := q.c.hosts.sessions.SessionForHost(fence.HostID)
	if !ok {
		return "", fmt.Errorf("host `%s` has no Herdr session configured", fence.HostID)
	}
	read, err := q.c.rt.HerdrPort.PaneRead(ctx, fence, session, pane, ports.PaneReadVisible, 60)
	return read.Text, err
}

func (q *quotaRun) Connected(ctx context.Context, fence ports.HostFence) bool {
	session, ok := q.c.hosts.sessions.SessionForHost(fence.HostID)
	if !ok {
		return false
	}
	up, err := q.c.rt.HostRuntime.IsConnected(ctx, fence, session)
	return err == nil && up
}

func (q *quotaRun) LocalHome() (string, bool) {
	home, err := os.UserHomeDir()
	return home, err == nil && home != ""
}

func (q *quotaRun) PollableHosts(ctx context.Context) []string { return q.c.pollableHosts(ctx) }

func (q *quotaRun) IdentitiesForHost(ctx context.Context, host string) []qm.IdentityCfg {
	return q.c.runnerTools().Identities(ctx, host)
}

func (q *quotaRun) RecheckIdentityLogin(ctx context.Context, host, name string) {
	fence, err := q.c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	q.c.hosts.recheck.RecheckIdentityLogin(ctx, host, name, *fence)
}

func (q *quotaRun) flushQueued(bot string) {
	w := q.c.lcSend.send
	if w == nil || w.Queue == nil {
		slog.Warn("runner hook not wired; skipped", "hook", "flush queued prompts", "bot", bot)
		return
	}
	w.Queue.ScheduleFlushQueued(bot)
}

func claudeProbeCwd(host, home string) string {
	if host == hosts.LocalHost {
		if cwd, err := os.Getwd(); err == nil {
			return cwd
		}
	}
	return home
}

func wireRunnersQuota(c *core) {
	now := c.rt.Clock.Now
	store := c.run.quotaStore
	push := runnersPush{c}
	auth := c.hosts.auth
	spaces := c.lcPoll.probes
	grokBackoff := rq.NewBackoff(now)
	q := &quotaRun{
		c:      c,
		locks:  rq.NewHostProbeLocks(),
		grok:   grokBackoff,
		marked: rq.MarkedPane{Clock: c.rt.Clock, Probe: spaces},
		claude: rq.NewClaudeProbeState(now),
		errors: c.hostSvc.agyErrors,
	}
	q.live = live.NewRuntime(c.store, q)
	q.expiry = rq.NewLoginExpiry(rq.ExpiryDeps{
		Fences: auth, FS: c.rt.LocalFS, Exec: c.rt.HostExec, Clock: c.rt.Clock,
		KindDisabled: func(ctx context.Context, host string) bool { return c.run.kindPrefs.KindDisabled(ctx, host, "claude") },
		Dirs:         q.claudeDirs, Detected: q.detectedExpiries,
		Push: runwire.LoginExpiryPush{Push: push, Cleared: push}, Emit: q,
	})
	clients := rq.HerdrProbeClients{Herdr: c.rt.HerdrPort, Sessions: q, Sockets: c.rt.HerdrPort}
	probes := rq.NewAgyProbes(c.rt.HostExec, auth, clients, q.marked, q.locks)
	c.run.probes = q
	c.run.agyProbes = probes

	c.rt.QuotaAccess = &runwire.QuotaAccess{
		Mode: c.rt.Mode, Store: store, Ids: c.run.peers.quotaIDs, Push: push, Cleared: push, NoFiveHour: store.NoFiveHour,
	}

	obs := c.lcObs.peers
	obs.mu.Lock()
	obs.limits = obsLimits{d: rq.ClearDeps{DB: c.store, Quotas: store, Push: c.run.peers.quotaPush, Judge: c.run.peers.judgeNoter, Ids: c.run.peers.quotaIDs}}
	obs.mu.Unlock()

	codex := rq.CodexDeps{
		Turns: c.turns,
		TurnHosts: func(ctx context.Context, bot *ports.BotID) (hosts []string, err error) {
			err = c.store.Read(func(conn db.CoreConn) (err error) {
				hosts, err = rq.CodexTurnHosts(ctx, conn, bot)
				return err
			})
			return hosts, err
		},
		KindDisabled: func(ctx context.Context, host string) bool { return c.run.kindPrefs.KindDisabled(ctx, host, "codex") },
		Fence:        auth.Fence, IsCurrent: q.isCurrent, Tools: c.hosts.tools, Detect: q.detect,
		RPC: c.run.models.CodexRPC, IdentityHome: c.run.models.IdentityHome, Identities: q.identities,
		Base: func(host, kind string, identity *string) string {
			return qm.QuotaBaseForHost(c.run.peers.quotaIDs, host, kind, identity)
		},
		Undecided: func(host string, identity *string) bool {
			_, err := qm.ResolveQuotaBase(c.run.peers.quotaIDs, host, "codex", identity)
			return err != nil
		},
		Store: store, Cold: store,
		Runs: func(ctx context.Context, host string) (runs []rq.CodexPaneRun, err error) {
			err = c.store.Read(func(conn db.CoreConn) (err error) {
				runs, err = rq.CodexPaneRuns(ctx, conn, host)
				return err
			})
			return runs, err
		},
		ReadPane: q.readCodexPane,
		RecordFooter: func(ctx context.Context, run, screen string) {
			q.live.RecordFooterFromScreen(ctx, run, screen)
			c.captureIdleHeadsUp(ctx, run, screen)
			c.considerCodexWarnings(run, screen)
		},
		ReadRollout: c.readCodexRollout,
		Sightings:   rq.NewSightings(),
		Now:         now,
	}

	claude := rq.ClaudeDeps{
		Fence: auth.Fence, IsCurrent: q.isCurrent, Home: auth.Home, Cwd: claudeProbeCwd, Tools: c.hosts.tools, Detect: q.detect,
		Identities: q.identities, Live: q.liveIdentities, Disabled: q.disabled("claude"), KindDisabled: func(ctx context.Context, host string) bool { return c.run.kindPrefs.KindDisabled(ctx, host, "claude") }, UnnamedRunning: q.unnamedClaude,
		Client: func(ctx context.Context, fence ports.HostFence) (rq.ProbePane, error) {
			return clients.ClientForFence(ctx, fence.HostID, fence)
		},
		Label: func(ctx context.Context, host string, account *string) string {
			return q.label(ctx, host, rq.ClaudeProbeLabel(account))
		},
		Pane: q.marked, Store: store, Record: q.recordClaude, EmitHostChanged: q.hostChanged,
		RefreshOnProbe: q.expiry.RefreshHostOnProbe, RefreshIfDue: q.expiry.RefreshHostIfDue,
		Locks: q.locks, State: q.claude, Rules: store, QuotaCfg: q.quotaCfg, Now: now,
	}

	grok := rq.GrokDeps{
		Disabled: func(ctx context.Context, host string) bool {
			return c.run.kindPrefs.KindDisabled(ctx, host, "grok") || c.run.kindPrefs.IdentityDisabled(ctx, host, "grok", grokDefaultAccount)
		},
		Fence: auth.Fence, IsCurrent: q.isCurrent, Home: auth.Home, Tools: c.hosts.tools, Detect: q.detect, MarkLoggedOut: q.markGrokLoggedOut,
		Client: clients.GrokClient,
		Label:  func(ctx context.Context, host string) string { return q.label(ctx, host, rq.GrokProbeLabel) },
		Probes: spaces, Store: store, Locks: q.locks, Backoff: grokBackoff, Sleep: c.rt.Clock.Sleep, Now: now,
		NewName: func() string { return rq.GrokProbeName(db.NewULID()) },
	}

	agy := rq.AgyDeps{
		Fence: auth.Fence, IsCurrent: q.isCurrent, RunIfCurrent: auth.RunIfCurrent, Tools: c.hosts.tools, Detect: q.detect, Home: auth.Home,
		Probes: probes, Identities: q.identities,
		KindDisabled:       func(ctx context.Context, host string) bool { return c.run.kindPrefs.KindDisabled(ctx, host, "agy") },
		DisabledIdentities: q.disabled("agy"),
		Store:              store,
		SetLoggedInQuiet:   q.setAgyLoggedIn,
		RecordIdentityLogin: func(ctx context.Context, host, name string, fence ports.HostFence, loggedIn bool) bool {
			return q.recordIdentity(ctx, host, name, fence, &loggedIn, nil, nil)
		},
		EmitHostChanged: q.hostChanged,
		Errors:          q.errors,
		Backoff:         rq.NewFencedCooldowns(now),
		AuthDenied:      rq.NewFencedCooldowns(now),
		Locks:           q.locks,
		Sleep:           c.rt.Clock.Sleep,
		Now:             now,
	}
	c.run.agy = &agy
	c.run.pollers = quotaPollers{codex: &codex, claude: &claude, grok: &grok}
	refresh := rq.AgyLoginRefresh{Deps: agy}
	kick := &rq.AgyKickstart{
		DB: c.store, Fences: auth, Tools: c.runnerTools(), Probes: probes, Quotas: store,
		Notify: runwire.KickNotify{Events: c.bus, Pusher: push, Flush: q.flushQueued},
		Models: c.run.modelsCache, Locks: q.locks, Ids: c.run.peers.quotaIDs, Clock: c.rt.Clock,
	}

	c.hosts.changes.ToolsJSON = func(host string, t map[string]tools.ToolInfo) any { return q.errors.ToolsJSON(host, t) }
	c.hosts.changes.ClaudeExpiry = func(host string) (any, bool) {
		exp := q.expiry.Expiries(host)
		return exp, len(exp) > 0
	}
	c.hosts.recheck.LoggedIn = func(ctx context.Context, host, name string, _ ports.HostFence) {
		agy.OnIdentityLoggedIn(ctx, host, name)
	}
	c.hosts.recheck.Unpark = func(host, name string, env map[string]string) {
		q.claude.UnparkIdentity(host, name, qm.IdentitySharesDefault("claude", env))
	}

	every := c.run.peers.creditEvery
	if every <= 0 {
		every = rq.CreditExpiryEvery
	}
	alerts := rq.InboxCreditAlerts{Store: c.store}
	c.recover = append(c.recover,
		step{order: stepNoFiveHour, name: "quota sync_no_five_hour", run: func(ctx context.Context) error {
			rq.SyncNoFiveHour(store, q.quotaCfg(ctx))
			return nil
		}},
		step{order: stepQuotaCache, name: "quota load_cache", run: func(ctx context.Context) error {
			if _, err := store.LoadCache(ctx); err != nil {
				slog.Warn("quota cache load failed; waiting for the first probe", "error", err)
			}
			return nil
		}},
	)
	c.loops = append(c.loops,
		loop{name: quotaCodexLoopName, restartable: true, run: func(ctx context.Context) { codex.Run(ctx, c.pollableHosts) }},
		loop{name: quotaClaudeLoopName, restartable: true, run: func(ctx context.Context) { claude.Run(ctx, c.pollableHosts) }},
		loop{name: quotaGrokLoopName, restartable: true, run: func(ctx context.Context) {
			grok.Run(ctx, func(ctx context.Context) { claude.SweepStale(ctx, c.pollableHosts(ctx)) }, c.pollableHosts)
		}},
		loop{name: quotaAgyLoopName, restartable: true, run: func(ctx context.Context) { agy.Run(ctx, c.pollableHosts) }},
		loop{name: rq.AgyLoginWatcherLoopName, restartable: true, run: rq.NewAgyLoginWatcher(refresh, auth, refresh, rq.NewAgyTokenProbe(c.rt.HostExec, c.rt.LocalFS, q), q, c.rt.Clock).Run},
		loop{name: rq.AgyIdentityPollerLoopName, restartable: true, run: rq.NewAgyIdentityPoller(q, q, c.rt.Clock).Run},
		loop{name: rq.AgyKickstartLoopName, restartable: true, run: rq.NewAgyKickstartLoop(kick, q, c.rt.Clock).Run},
		loop{name: weekRatioLoopName, restartable: true, run: func(ctx context.Context) {
			rq.RunWeekRatioTicker(ctx, c.rt.Clock, qm.RatioEvery, store.RefreshRatios)
		}},
		loop{name: coldBackfillLoopName, run: rq.ColdBackfill{Clock: c.rt.Clock, Files: c.rt.LocalFS, Homes: q.codexHomeUses, Store: store}.Run},
		loop{name: creditExpiryLoopName, run: func(ctx context.Context) {
			rq.RunCreditExpiryTicker(ctx, c.rt.Clock, every, store.Readings, alerts, func(key, id string, err error) {
				slog.Warn("reset credit expiry: pushing the alert failed", "key", key, "credit", id, "error", err)
			})
		}},
	)
}

var (
	_ rq.RemoteProbeSessions    = (*quotaRun)(nil)
	_ rq.HostChangedEmitter     = (*quotaRun)(nil)
	_ rq.TokenHosts             = (*quotaRun)(nil)
	_ rq.PollableHostList       = (*quotaRun)(nil)
	_ rq.AgyIdentityRecheckDeps = (*quotaRun)(nil)
	_ live.Emitter              = (*quotaRun)(nil)
	_ runaux.AgyPanePort        = (*rq.AgyProbes)(nil)
)
