package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

func pollDeref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

type pollClient struct {
	herdr   ports.HerdrPort
	fence   ports.HostFence
	session ports.SessionID
}

func (c *core) botHost(ctx context.Context, bot ports.BotID) (string, error) {
	var host string
	err := c.store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return host, err
}

func (c *core) pollClientFor(ctx context.Context, run db.Run) (pollClient, error) {
	none := ports.NewPortError(ports.PortUnavailable, "no Herdr session is available for run `"+run.ID+"`")
	var handed *string
	var host string
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		if handed, err = db.BotHandedOffTo(ctx, q, run.BotID); err != nil {
			return err
		}
		host, err = db.BotHost(ctx, q, run.BotID)
		return err
	}); err != nil {
		return pollClient{}, err
	}
	if handed != nil {
		return pollClient{}, observewire.ErrHandedOff
	}
	runtime := c.rt.HostRuntime
	fence, err := runtime.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return pollClient{}, none
	}
	session := ""
	if run.HerdrSession != nil {
		session = *run.HerdrSession
	}
	if session == "" {
		found, err := runtime.SessionForBot(ctx, run.BotID, host)
		if err != nil || found == nil {
			return pollClient{}, none
		}
		session = *found
	}
	connected, err := runtime.IsConnected(ctx, *fence, session)
	if err != nil || !connected {
		return pollClient{}, none
	}
	after, err := c.botHost(ctx, run.BotID)
	if err != nil {
		return pollClient{}, err
	}
	if current, err := c.hosts.auth.IsCurrent(ctx, *fence); err != nil || !current || after != host {
		return pollClient{}, ports.NewPortError(ports.PortConflict, "host `"+host+"` changed while resolving run `"+run.ID+"`")
	}
	return pollClient{herdr: c.rt.HerdrPort, fence: *fence, session: session}, nil
}

func (p pollClient) Fence() ports.HostFence { return p.fence }

func (p pollClient) AgentGet(ctx context.Context, pane string) (*ports.HerdrAgentInfo, error) {
	return p.herdr.AgentGet(ctx, p.fence, p.session, pane)
}

func (p pollClient) read(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	return p.herdr.PaneRead(ctx, p.fence, p.session, pane, source, lines)
}

func (p pollClient) styled(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (string, error) {
	r, err := p.herdr.PaneReadANSI(ctx, p.fence, p.session, pane, source, lines)
	if err != nil {
		return "", err
	}
	if r.PaneID != "" && r.PaneID != pane {
		return "", ports.NewPortError(ports.PortConflict, "pane.read returned pane "+r.PaneID+" while reading "+pane)
	}
	return r.Text, nil
}

type pollPane struct{ pollClient }

func (p pollPane) Read(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (poller.PaneRead, error) {
	r, err := p.read(ctx, pane, source, lines)
	if err != nil {
		return poller.PaneRead{}, err
	}
	return poller.PaneRead{Text: r.Text, Format: r.Format, Revision: r.Revision}, nil
}

func (p pollPane) ReadStyled(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (poller.PaneRead, error) {
	r, err := p.herdr.PaneReadANSI(ctx, p.fence, p.session, pane, source, lines)
	if err != nil {
		return poller.PaneRead{}, err
	}
	return poller.PaneRead{Text: r.Text, Format: r.Format, Revision: r.Revision}, nil
}

type pollFallbackPane struct{ pollClient }

func (p pollFallbackPane) Read(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	return p.read(ctx, pane, source, lines)
}

func (p pollFallbackPane) Columns(ctx context.Context, pane string) (uint32, bool) {
	l, ok, err := p.herdr.PaneSize(ctx, p.fence, p.session, pane)
	return l.Cols, err == nil && ok
}

type pollSpoolHosts struct{ c *core }

func (h pollSpoolHosts) Fence(ctx context.Context, host string) (ports.HostFence, bool) {
	f, err := h.c.hosts.auth.Fence(ctx, host)
	if err != nil || f == nil {
		return ports.HostFence{}, false
	}
	return *f, true
}

func (h pollSpoolHosts) ConnectedRemotes(context.Context) []string {
	links, err := h.c.hosts.sessions.Links()
	if err != nil {
		slog.Warn("hook spool: could not list the connected hosts", "error", err)
		return nil
	}
	var out []string
	for _, l := range links {
		if l.Connected && l.Name != hosts.LocalHost {
			out = append(out, l.Name)
		}
	}
	return out
}

type pollJudge struct{ c *core }

var (
	_ judge.AskDeps            = pollJudge{}
	_ judge.CollisionDeps      = pollJudge{}
	_ judge.ReportDeps         = pollJudge{}
	_ judge.StuckDeps          = pollJudge{}
	_ observewire.ClaimChecker = pollJudge{}
)

func (j pollJudge) config(context.Context) judge.Config {
	cfg, err := j.c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("judge: config unreadable, treating it as disabled", "error", err)
		return judge.Config{}
	}
	return judge.Config{Enabled: cfg.Judge.Enabled, Projects: cfg.Judge.Projects, MaxPerHour: int64(cfg.Judge.MaxPerHour), Model: cfg.Judge.Model}
}

func (j pollJudge) Emit(ctx context.Context, event string, payload map[string]any) {
	if err := j.c.bus.Emit(ctx, event, payload); err != nil {
		slog.Warn("judge event not emitted", "event", event, "error", err)
	}
}

func (j pollJudge) KeyReady(ctx context.Context) bool {
	cfg, err := j.c.hosts.cfg.Get()
	return err == nil && askDeps{c: j.c, keyFile: cfg.Judge.KeyFile}.KeyReady(ctx)
}

func (j pollJudge) QuestionPending(ctx context.Context, bot db.Bot, run db.Run, tool string) bool {
	return askDeps{c: j.c, host: j.c.pending.jev.host}.QuestionPending(ctx, bot, run, tool)
}

func (j pollJudge) InsertSystemMessage(ctx context.Context, conversation, note string) error {
	_, err := j.c.lcPoll.messages.Insert(ctx, messages.NewMessage{ConversationID: conversation, Role: "system", Content: note, Source: "system"})
	return err
}

func (j pollJudge) ReadPane(ctx context.Context, run db.Run, pane, kind string) (string, bool, error) {
	client, err := j.c.pollClientFor(ctx, run)
	if err != nil {
		return "", false, nil
	}
	styled, err := client.styled(ctx, pane, ports.PaneReadVisible, 60)
	if err != nil {
		return "", false, err
	}
	return composer.PlainWithoutHints(kind, styled), true, nil
}

func (j pollJudge) CheckClaimCollision(ctx context.Context, ask hookproc.ClaimAsk) error {
	claim := judge.ClaimAsk{
		ProjectID: ask.ProjectID, Caller: ask.Caller, Title: ask.Title, Child: ask.Child,
		ChildBotID: pollDeref(ask.ChildBotID), ClaimID: pollDeref(ask.ClaimID), Branch: pollDeref(ask.Branch),
	}
	if ask.Issue != nil {
		n := int64(*ask.Issue)
		claim.Issue = &n
	}
	return j.c.lcPoll.judge.CheckClaim(ctx, j.config(ctx), j, claim)
}

func (c *core) shadowLimitHit(bot db.Bot, run ports.RunID, line, screen string) {
	ctx := context.Background()
	cfg := c.lcPoll.judgePort.config(ctx)
	if !cfg.Enabled {
		return
	}
	sample := judge.Sample{BotID: bot.ID, RunID: run, ProjectID: bot.ProjectID, Kind: bot.Kind, MatchedLine: line, Screen: screen}
	c.rt.BgTasks.Go(ctx, "judge shadow", func(ctx context.Context) {
		if err := c.lcPoll.judge.Observe(ctx, cfg, sample); err != nil {
			slog.Debug("judge shadow skipped", "error", err)
		}
	})
}

type pollLimits struct{ c *core }

func (l pollLimits) ClearLimitHitForBotIfOlderThan(ctx context.Context, bot db.Bot, at time.Time) (bool, error) {
	r := l.c.lcObs.hooks.resolve()
	d := runquota.ClearDeps{DB: l.c.store, Quotas: r.quotas, Push: l.c.run.peers.quotaPush, Judge: l.c.lcPoll.judge, Ids: r.quotaIDs}
	if d.Push == nil {
		d.Push = obsNoop{}
	}
	return runquota.ClearLimitHitForBotIfOlderThan(ctx, d, bot, at)
}
