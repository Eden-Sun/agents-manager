package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agytty"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *core) assignStopPeers() {
	p := c.lcRun.peers
	p.StopPreview = c.stopPreview
	p.WriteRemotePrivateFile = c.writeRemotePrivateFile
	p.ClaudeWorkingReport = c.claudeWorkingState
	p.RestoreAgyEcho = c.restoreAgyEcho
	p.RecordDelivery = func(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord, at string) {
		if s := c.lcSend.send; s != nil && s.Owed != nil {
			s.Owed.RecordDelivery(ctx, bot, turn, rec, at)
			return
		}
		slog.Warn("delivery not recorded: owed service is not wired", "bot", bot, "turn", turn)
	}
	p.MarkRunExited = func(ctx context.Context, run, reason string) queue.RunExit {
		if s := c.lcSend.send; s != nil && s.Queue != nil {
			exit, _ := s.Queue.MarkRunExited(ctx, run, reason)
			return exit
		}
		slog.Warn("run exit not recorded: queue service is not wired", "run", run, "reason", reason)
		return queue.ExitNotRecorded
	}
	p.ModelsList = func(ctx context.Context, host, kind string) (map[string]any, error) {
		return sendModels{c}.ModelsList(ctx, host, kind, nil, false)
	}
	p.UnwatchPane = func(_ context.Context, host, session, pane string) {
		c.events.registry.Unwatch(paneKey(host, session, pane))
	}
}

func (c *core) stopPreview(ctx context.Context, bot ports.BotID, fence *ports.HostFence) bool {
	svc := c.preview.service
	if svc == nil {
		slog.Warn("preview cleanup skipped: preview service is not wired", "bot", bot)
		return false
	}
	if fence == nil {
		svc.StopForBot(ctx, bot)
		return true
	}
	ran, err := c.hosts.auth.RunIfCurrent(ctx, *fence, func(ctx context.Context) error {
		svc.StopForBot(ctx, bot)
		return nil
	})
	if err != nil {
		slog.Warn("preview cleanup: host fence unreadable", "bot", bot, "host", fence.HostID, "error", err)
	}
	return ran
}

type agyEchoIO struct {
	c       *core
	ctx     context.Context
	fence   ports.HostFence
	session ports.SessionID
}

func (e agyEchoIO) PaneProcessInfo(pane string) ([]herdr.ProcessInfo, error) {
	procs, err := e.c.rt.HerdrPort.PaneProcessInfo(e.ctx, e.fence, e.session, pane)
	if err != nil {
		return nil, err
	}
	out := make([]herdr.ProcessInfo, 0, len(procs))
	for _, p := range procs {
		out = append(out, herdr.ProcessInfo{Argv: p.Argv, Argv0: p.Argv0, Pid: p.PID})
	}
	return out, nil
}

func (e agyEchoIO) Sh(ctx context.Context, _, script string, timeout time.Duration) (ports.ExecResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return e.c.rt.HostExec.Exec(ctx, e.fence, script, nil)
}

func (c *core) restoreAgyEcho(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string) {
	io := agyEchoIO{c: c, ctx: ctx, fence: fence, session: session}
	if got := agytty.RestoreEcho(ctx, io, fence.HostID, io, pane); got == agytty.Restored {
		slog.Info("agy echo: restored raw tty after the interrupt", "host", fence.HostID, "pane", pane)
	}
}

func wireRunnersWatch(c *core) error {
	if c.lcRun.peers == nil {
		return errors.New("runners_watch needs lifecycle_run")
	}
	rt := c.events.runtime
	if rt == nil {
		return nil
	}
	c.lcRun.peers.WatchPane = func(_ context.Context, host, session, pane string) { rt.WatchPane(host, session, pane) }
	return nil
}

func (c *core) sweepStuckTurns(ctx context.Context, host string) bool {
	if c.lcPoll.stuck == nil {
		return false
	}
	c.lcPoll.stuck.Sweep(ctx, &host)
	return true
}
