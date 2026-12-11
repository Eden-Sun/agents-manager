package runwire

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type Authority interface {
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
	DaemonURL(ctx context.Context, fence ports.HostFence, port uint16) (string, bool)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
}

func notWired(what string) error {
	return ports.NewPortError(ports.PortUnavailable, what+" 還沒接線")
}

type LateAuthority struct{ Get func() Authority }

var _ Authority = LateAuthority{}

func (a LateAuthority) inner() Authority {
	if a.Get == nil {
		return nil
	}
	return a.Get()
}

func (a LateAuthority) Resolve(host ports.HostID) (hostexec.HostEntry, bool) {
	if in := a.inner(); in != nil {
		return in.Resolve(host)
	}
	return hostexec.HostEntry{}, false
}

func (a LateAuthority) CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if in := a.inner(); in != nil {
		return in.CurrentFence(ctx, host)
	}
	return nil, notWired("hostauth")
}

func (a LateAuthority) Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if in := a.inner(); in != nil {
		return in.Fence(ctx, host)
	}
	return nil, notWired("hostauth")
}

func (a LateAuthority) IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error) {
	if in := a.inner(); in != nil {
		return in.IsCurrent(ctx, fence)
	}
	return false, notWired("hostauth")
}

func (a LateAuthority) Home(ctx context.Context, fence ports.HostFence) (string, error) {
	if in := a.inner(); in != nil {
		return in.Home(ctx, fence)
	}
	return "", notWired("hostauth")
}

func (a LateAuthority) DaemonURL(ctx context.Context, fence ports.HostFence, port uint16) (string, bool) {
	if in := a.inner(); in != nil {
		return in.DaemonURL(ctx, fence, port)
	}
	return "", false
}

func (a LateAuthority) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	if in := a.inner(); in != nil {
		return in.RunIfCurrent(ctx, fence, fn)
	}
	return false, notWired("hostauth")
}

type LateHostRuntime struct{ B *Base }

var _ ports.HostRuntime = LateHostRuntime{}

func (h LateHostRuntime) PortMode() ports.Mode { return h.B.RT.Mode }

func (h LateHostRuntime) CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if in := h.B.RT.HostRuntime; in != nil {
		return in.CurrentFence(ctx, host)
	}
	return nil, notWired("HostRuntime")
}

func (h LateHostRuntime) SessionForBot(ctx context.Context, bot ports.BotID, host ports.HostID) (*ports.SessionID, error) {
	if in := h.B.RT.HostRuntime; in != nil {
		return in.SessionForBot(ctx, bot, host)
	}
	return nil, notWired("HostRuntime")
}

func (h LateHostRuntime) SessionForRun(ctx context.Context, run ports.RunID) (*ports.SessionID, error) {
	if in := h.B.RT.HostRuntime; in != nil {
		return in.SessionForRun(ctx, run)
	}
	return nil, notWired("HostRuntime")
}

func (h LateHostRuntime) IsConnected(ctx context.Context, fence ports.HostFence, session ports.SessionID) (bool, error) {
	if in := h.B.RT.HostRuntime; in != nil {
		return in.IsConnected(ctx, fence, session)
	}
	return false, notWired("HostRuntime")
}

type LateTranscripts struct{ B *Base }

var _ ports.TranscriptAccess = LateTranscripts{}

func (t LateTranscripts) PortMode() ports.Mode { return t.B.RT.Mode }

func (t LateTranscripts) LocalCodexRolloutPath(ctx context.Context, bot ports.BotID, session ports.SessionID) (string, bool, error) {
	if in := t.B.RT.Transcripts; in != nil {
		return in.LocalCodexRolloutPath(ctx, bot, session)
	}
	return "", false, notWired("Transcripts")
}

func (t LateTranscripts) RemoteCodexRolloutRead(ctx context.Context, run ports.RunID, bot ports.BotID, session ports.SessionID, offset *uint64, capBytes uint64) (*ports.RemoteRollout, bool, error) {
	if in := t.B.RT.Transcripts; in != nil {
		return in.RemoteCodexRolloutRead(ctx, run, bot, session, offset, capBytes)
	}
	return nil, false, notWired("Transcripts")
}

func (t LateTranscripts) ReadSessionTranscript(ctx context.Context, bot ports.BotID, kind string, session ports.SessionID, offset *uint64, capBytes uint64) (*ports.TranscriptChunk, bool, error) {
	if in := t.B.RT.Transcripts; in != nil {
		return in.ReadSessionTranscript(ctx, bot, kind, session, offset, capBytes)
	}
	return nil, false, notWired("Transcripts")
}

type LateConfig struct{ B *Base }

var _ ports.ConfigReader = LateConfig{}

func (c LateConfig) PortMode() ports.Mode { return c.B.RT.Mode }

func (c LateConfig) Path() string {
	if in := c.B.RT.ConfigReader; in != nil {
		return in.Path()
	}
	return ""
}

func (c LateConfig) Snapshot(ctx context.Context) (ports.ConfigSnapshot, error) {
	if in := c.B.RT.ConfigReader; in != nil {
		return in.Snapshot(ctx)
	}
	return ports.ConfigSnapshot{}, notWired("ConfigReader")
}

func (c LateConfig) AgentsFresh(ctx context.Context) (ports.AgentsConfig, error) {
	if in := c.B.RT.ConfigReader; in != nil {
		return in.AgentsFresh(ctx)
	}
	return ports.AgentsConfig{}, notWired("ConfigReader")
}

func (c LateConfig) Identity(ctx context.Context, host ports.HostID, name string) (*ports.IdentityInfo, error) {
	if in := c.B.RT.ConfigReader; in != nil {
		return in.Identity(ctx, host, name)
	}
	return nil, notWired("ConfigReader")
}

func (c LateConfig) Host(ctx context.Context, name ports.HostID) (*ports.HostCfgInfo, error) {
	if in := c.B.RT.ConfigReader; in != nil {
		return in.Host(ctx, name)
	}
	return nil, notWired("ConfigReader")
}

type LateEvents struct{ B *Base }

var _ ports.EventSink = LateEvents{}

func (e LateEvents) PortMode() ports.Mode { return e.B.RT.Mode }

func (e LateEvents) Emit(ctx context.Context, event ports.EventEnvelope) (ports.EventSeq, error) {
	if in := e.B.RT.EventSink; in != nil {
		return in.Emit(ctx, event)
	}
	return 0, notWired("EventSink")
}

func (e LateEvents) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	if in := e.B.RT.EventSink; in != nil {
		return in.BotStatusChanged(ctx, bot)
	}
	return notWired("EventSink")
}

func (e LateEvents) CurrentSeq() ports.EventSeq {
	if in := e.B.RT.EventSink; in != nil {
		return in.CurrentSeq()
	}
	return 0
}

type statusEmitter struct{ b *Base }

func (s statusEmitter) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	return s.b.botStatus(ctx, bot)
}

func (b *Base) codexHistory() codexrollout.CodexHistoryHost {
	if b.Peers.CodexHistory == nil {
		return nil
	}
	return b.Peers.CodexHistory()
}

func (b *Base) localTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	if b.Peers.TranscriptRoots == nil {
		return false
	}
	roots := b.Peers.TranscriptRoots(bot)
	if roots == nil {
		return false
	}
	return transcriptread.LocalAllowedFor(ctx, b.RT.LocalFS, roots, path)
}

func (b *Base) markRunExited(ctx context.Context, runID, reason string) queue.RunExit {
	if f := b.Peers.MarkRunExited; f != nil {
		return f(ctx, runID, reason)
	}
	if q, err := use(b.Peers.Queue); err == nil {
		exit, _ := q.MarkRunExited(ctx, runID, reason)
		return exit
	}
	slog.Warn("run exit not recorded: queue 還沒接線", "run", runID, "reason", reason)
	return queue.ExitNotRecorded
}
