package main

import (
	"context"
	"log/slog"
	"os"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/remoterollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pendingquestion"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type apiPendingWiring struct {
	local      pendingLocal
	remote     *pendingquestion.Remote
	rollouts   *remoterollout.Reader
	codexAsync *codexasync.Observer
	judge      *judge.Service
	jev        pendingJev
}

func wireAPIPending(c *core) error {
	roots := *c.lcObs.roots
	roots.Identities = pendingIdentities{c}
	live := codexLive{c}
	p := apiPendingWiring{
		local: pendingLocal{c: c, roots: roots},
		remote: pendingquestion.NewRemote(observewire.NewPendingTailDeps(observewire.TranscriptDeps{
			Clients: c.pendingClients(), Roots: roots, Homes: c.hosts.auth, Exec: c.rt.HostExec,
		}), c.rt.BgTasks),
		rollouts: remoterollout.New(remoterollout.Deps{
			Store: c.store, Hosts: rolloutHosts{c}, Exec: c.rt.HostExec, Tasks: c.rt.BgTasks, LiveSession: live.session,
			IdentityEnv: func(ctx context.Context, host, name string) (map[string]string, bool) {
				id := pendingIdentities{c}.ForHost(ctx, host, name)
				if id == nil {
					return nil, false
				}
				return id.Env, true
			},
			LaunchRev: launchrev.Of, Now: c.rt.Clock.Now,
		}),
		judge: c.lcPoll.judge,
	}
	async, err := codexasync.New(c.lifetime(), codexasync.Deps{
		Store: c.store, Panes: c.rt.RunPaneReader, Sessions: live,
		Rollouts: codexRollouts{c: c, roots: roots, remote: p.rollouts},
		Tasks:    c.rt.BgTasks,
		EmitBotStatus: func(ctx context.Context, bot string) {
			liveIO{c}.emitStatus(ctx, bot)
		},
	})
	if err != nil {
		return err
	}
	p.codexAsync = async
	p.jev = pendingJev{c: c, judge: p.judge, host: pendingHost{pendingLocal: p.local, remote: p.remote}}
	c.pending = p
	c.rt.Transcripts = codexCacheTranscripts{TranscriptAccess: observewire.WithRemoteRollout(c.rt.Transcripts, p.rollouts.Read), mode: c.rt.Mode, reader: p.rollouts}
	return nil
}

func (c *core) pendingClients() observewire.RunClients {
	return observewire.RunClients{Store: c.store, Hosts: c.hosts.auth, Sessions: pendingSessions{c}, Herdr: c.rt.HerdrPort}
}

type pendingSessions struct{ c *core }

func (s pendingSessions) SessionForHost(_ context.Context, host ports.HostID) (ports.SessionID, bool) {
	return s.c.hosts.sessions.SessionForHost(host)
}

type pendingIdentities struct{ c *core }

func (p pendingIdentities) ForHost(ctx context.Context, host, name string) *ports.IdentityInfo {
	id, err := p.c.hosts.identities.IdentityForHost(ctx, host, name)
	if err != nil {
		slog.Warn("pending-question: identity unreadable", "host", host, "identity", name, "error", err)
		return nil
	}
	return id
}

func (p pendingIdentities) LocalHome() string {
	if p.c.rt.Mode != ports.ModeLive {
		_ = p.c.outbound.guard("pending-question 讀使用者家目錄")
		return ""
	}
	home, _ := os.UserHomeDir()
	return home
}

type pendingLocal struct {
	c     *core
	roots observewire.RootDeps
}

func (p pendingLocal) LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return p.roots.LocalTranscriptAllowed(ctx, bot, path)
}

func (p pendingLocal) ReadLocalTail(ctx context.Context, path string, max int64) (string, bool) {
	return transcriptread.ReadTail(ctx, p.c.rt.LocalFS, path, max)
}

type pendingHost struct {
	pendingLocal
	remote *pendingquestion.Remote
}

var _ pendingquestion.Host = pendingHost{}

func (h pendingHost) BotHost(ctx context.Context, botID string) (string, error) {
	var host string
	err := h.c.store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	return host, err
}

func (h pendingHost) RemotePendingTail(ctx context.Context, bot db.Bot, run db.Run, host string, max int64) (string, bool, error) {
	return h.remote.RemotePendingTail(ctx, bot, run, host, max)
}

type rolloutHosts struct{ c *core }

func (h rolloutHosts) Fence(ctx context.Context, host string) (ports.HostFence, bool, error) {
	fence, err := h.c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return ports.HostFence{}, false, err
	}
	return *fence, true, nil
}

func (h rolloutHosts) Connected(_ context.Context, fence ports.HostFence) bool {
	return h.c.hosts.authority.ConnectedAt(fence)
}

func (h rolloutHosts) IsCurrent(ctx context.Context, fence ports.HostFence) bool {
	ok, err := h.c.hosts.auth.IsCurrent(ctx, fence)
	return err == nil && ok
}

func (h rolloutHosts) RemotePath(_ context.Context, fence ports.HostFence) string {
	entry, ok := h.c.hosts.auth.Resolve(fence.HostID)
	if !ok || entry.Generation != fence.Generation {
		return ""
	}
	return entry.Cfg.RemotePath
}

type codexLive struct{ c *core }

func (l codexLive) session(ctx context.Context, run db.Run, pane string) (session string, bound, reachable bool) {
	client, err := l.c.pendingClients().For(ctx, run)
	if err != nil || !l.c.hosts.sessions.SessionRoutable(client.Fence().HostID, client.Session()) {
		return "", false, false
	}
	agent, err := l.c.rt.HerdrPort.AgentGet(ctx, client.Fence(), client.Session(), pane)
	if err != nil || agent == nil || agent.PaneID != pane || (agent.Kind != "" && agent.Kind != "codex") {
		return "", false, true
	}
	if idle := l.c.lcPoll.codexIdle; idle != nil {
		idle.Observe(run.ID, *agent)
	}
	s := agent.AgentSession
	if s == nil || (s.Kind != nil && *s.Kind != "id") {
		return "", false, true
	}
	session = strings.TrimSpace(s.Value)
	return session, session != "", true
}

func (l codexLive) LiveSession(ctx context.Context, run db.Run, pane string) (string, bool) {
	session, bound, _ := l.session(ctx, run, pane)
	return session, bound
}

type codexRollouts struct {
	c      *core
	roots  observewire.RootDeps
	remote *remoterollout.Reader
}

func (r codexRollouts) LocalTail(ctx context.Context, bot db.Bot, session string) (string, bool) {
	home, ok := r.roots.CodexHome(ctx, bot)
	if !ok {
		return "", false
	}
	path, ok := transcriptread.CodexSessionLog(ctx, r.c.rt.LocalFS, home, session)
	if !ok {
		return "", false
	}
	return transcriptread.ReadTail(ctx, r.c.rt.LocalFS, path, codexasync.TailBytes)
}

func (r codexRollouts) RemotePending(ctx context.Context, bot db.Bot, run db.Run, host, session string) ([]codexasync.AsyncQuestion, bool) {
	return r.remote.RemotePending(ctx, bot, run, host, session)
}

type pendingJev struct {
	c     *core
	judge *judge.Service
	host  pendingHost
}

func (j pendingJev) HintFor(ctx context.Context, bot db.Bot, runID, toolUseID string, input map[string]any, fresh bool) map[string]any {
	snap, err := j.c.rt.ConfigReader.Snapshot(ctx)
	if err != nil {
		slog.Warn("judge ask_option hint skipped: config unreadable", "error", err)
		return nil
	}
	cfg := judge.Config{Enabled: snap.Judge.Enabled, Projects: snap.Judge.Projects, MaxPerHour: int64(snap.Judge.MaxPerHour), Model: snap.Judge.Model}
	return j.judge.HintFor(ctx, cfg, askDeps{c: j.c, host: j.host, keyFile: snap.Judge.KeyFile}, j.c.rt.BgTasks, bot, runID, toolUseID, input, fresh)
}

type askDeps struct {
	c       *core
	host    pendingHost
	keyFile string
}

var _ judge.AskDeps = askDeps{}

func (d askDeps) Emit(_ context.Context, event string, payload map[string]any) {
	d.c.apiEmit(event, payload)
}

func (d askDeps) KeyReady(ctx context.Context) bool {
	if d.c.rt.Mode != ports.ModeLive {
		_ = d.c.outbound.guard("judge 讀金鑰檔")
		return false
	}
	return judge.KeyReady(ctx, keyfile.Store{Files: d.c.rt.LocalFS, Config: d.c.rt.ConfigReader}, d.keyFile)
}

func (d askDeps) QuestionPending(ctx context.Context, bot db.Bot, run db.Run, tool string) bool {
	return pendingquestion.QuestionPending(ctx, d.c.rt.BgTasks, d.host, bot, run, tool)
}
