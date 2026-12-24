package observewire

import (
	"context"
	"errors"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HostGate interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
}

type Sessions interface {
	SessionForHost(ctx context.Context, host ports.HostID) (ports.SessionID, bool)
}

type RunClients struct {
	Store    *db.CoreStore
	Hosts    HostGate
	Sessions Sessions
	Herdr    ports.HerdrPort
}

type RunClient struct {
	fence   ports.HostFence
	session ports.SessionID
	herdr   ports.HerdrPort
}

var ErrHandedOff = errors.New("the bot is handed off or its handoff state is unreadable")

func (c RunClients) For(ctx context.Context, run db.Run) (*RunClient, error) {
	var (
		handed *string
		host   string
		bot    *db.Bot
	)
	err := c.Store.Read(func(q db.CoreConn) (err error) {
		if handed, err = db.BotHandedOffTo(ctx, q, run.BotID); err != nil {
			return err
		}
		if host, err = db.BotHost(ctx, q, run.BotID); err != nil {
			return err
		}
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if handed != nil {
		return nil, ErrHandedOff
	}
	session, ok := "", false
	switch {
	case run.HerdrSession != nil && *run.HerdrSession != "":
		session, ok = *run.HerdrSession, true
	case bot == nil:
	case host == hostexec.LocalHost && bot.HerdrSession != nil:
		session, ok = *bot.HerdrSession, true
	default:
		session, ok = c.Sessions.SessionForHost(ctx, host)
	}
	if !ok {
		return nil, fmt.Errorf("no herdr session for run `%s`", run.ID)
	}
	fence, err := c.Hosts.Fence(ctx, host)
	if err != nil {
		return nil, err
	}
	if fence == nil {
		return nil, fmt.Errorf("unknown host `%s`", host)
	}
	return &RunClient{fence: *fence, session: session, herdr: c.Herdr}, nil
}

func (c *RunClient) Fence() ports.HostFence { return c.fence }

func (c *RunClient) Session() ports.SessionID { return c.session }

func (c *RunClient) Read(ctx context.Context, pane, source string, lines uint32) (observed.PaneRead, error) {
	r, err := c.herdr.PaneRead(ctx, c.fence, c.session, pane, ports.PaneReadSource(source), lines)
	if err != nil {
		return observed.PaneRead{}, err
	}
	return observed.PaneRead{Text: r.Text, PaneID: r.PaneID, Source: r.Source, Format: r.Format, Truncated: r.Truncated}, nil
}

func (c *RunClient) AgentStatus(ctx context.Context, pane string) (string, bool, error) {
	a, err := c.herdr.AgentGet(ctx, c.fence, c.session, pane)
	if err != nil || a == nil {
		return "", false, err
	}
	return a.Status, true, nil
}

func TargetEpoch(h HostGate, fence ports.HostFence) (int64, bool) {
	if fence.HostID == hostexec.LocalHost {
		return 0, false
	}
	entry, ok := h.Resolve(fence.HostID)
	if !ok || entry.Generation != fence.Generation {
		return 0, false
	}
	return hosts.TargetEpoch(entry.Cfg), true
}

type QueueFlusher interface {
	ScheduleFlushQueued(bot ports.BotID)
}

type BackgroundJobs interface {
	Known(runID string) (uint32, bool)
}

type BlockedReasons interface {
	IsSet(run ports.RunID) bool
	Forget(run ports.RunID)
}

type ChildAlerts interface {
	Forget(bot ports.BotID)
}

type ObservedDeps struct {
	Clients    RunClients
	Sink       ports.EventSink
	Queue      QueueFlusher
	Background BackgroundJobs
	Blocked    BlockedReasons
	Alerts     ChildAlerts
}

type observedHost struct{ d ObservedDeps }

func NewObservedHost(d ObservedDeps) observed.Host { return observedHost{d: d} }

func (h observedHost) ClientFor(ctx context.Context, run db.Run) (observed.Client, error) {
	c, err := h.d.Clients.For(ctx, run)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (h observedHost) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	return h.d.Clients.Hosts.RunIfCurrent(ctx, fence, fn)
}

func (h observedHost) TargetEpoch(_ context.Context, fence ports.HostFence) (int64, bool) {
	return TargetEpoch(h.d.Clients.Hosts, fence)
}

func (h observedHost) BotStatusChanged(ctx context.Context, bot ports.BotID) {
	warnOn("observed: bot_status", h.d.Sink.BotStatusChanged(ctx, bot), "bot", bot)
}

func (h observedHost) ScheduleFlushQueued(bot ports.BotID) { h.d.Queue.ScheduleFlushQueued(bot) }

func (h observedHost) KnownBackgroundJobs(run ports.RunID) (uint32, bool) {
	return h.d.Background.Known(run)
}

func (h observedHost) BlockedReasonSet(run ports.RunID) bool { return h.d.Blocked.IsSet(run) }

func (h observedHost) ForgetBlockedReason(run ports.RunID) { h.d.Blocked.Forget(run) }

func (h observedHost) ForgetChildAlerts(bot ports.BotID) { h.d.Alerts.Forget(bot) }

type observedScreen struct{ parser ports.CaptureParser }

func NewObservedScreen(parser ports.CaptureParser) observed.Screen {
	return observedScreen{parser: parser}
}

func (s observedScreen) IsScreenBusy(text string) bool { return poller.IsScreenBusy(s.parser, text) }

func (s observedScreen) StillBusy(text string) bool {
	if busy, present := screen.OSC7501Busy(text); present {
		return busy
	}
	return s.parser.StillBusy(text)
}

func (s observedScreen) PaneAwaitsInput(kind, text string) bool {
	if kinds.Harness(kind) == "claude" {
		if awaits, present := screen.OSC7501AwaitsInput(text); present {
			return awaits
		}
	}
	return composer.PaneAwaitsInput(kind, text)
}

func (s observedScreen) ComposerVisible(text string) bool { return claude.ComposerVisible(text) }

func (s observedScreen) ComposerStatusRows(tail []string) ([]string, []string, bool) {
	return claude.ComposerStatusRows(tail)
}

func (s observedScreen) ActiveStatusRow(line string) bool { return claude.ActiveStatusRow(line) }
