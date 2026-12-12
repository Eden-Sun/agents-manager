package main

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/idlesleep"
)

var errMusePaneUnreadable = errors.New("muse pane 讀不到")

func (c *core) musePaneShell(ctx context.Context, run db.Run, pane string) (ports.HerdrPaneShell, error) {
	var handedOff *string
	if err := c.store.Read(func(q db.CoreConn) error {
		var err error
		handedOff, err = db.BotHandedOffTo(ctx, q, run.BotID)
		return err
	}); err != nil {
		return ports.HerdrPaneShell{}, err
	}
	if handedOff != nil {
		return ports.HerdrPaneShell{}, errMusePaneUnreadable
	}
	return idlesleep.HerdrPaneShells{Store: c.store, Herdr: c.rt.HerdrPort, HostRun: c.rt.HostRuntime}.PaneShell(ctx, run, pane)
}

func (c *core) museRunningVersion(ctx context.Context, run db.Run) (*string, error) {
	if run.PaneID == nil {
		return nil, errMusePaneUnreadable
	}
	shell, err := c.musePaneShell(ctx, run, *run.PaneID)
	if err != nil {
		return nil, err
	}
	if len(shell.ForegroundProcesses) == 0 {
		return nil, errMusePaneUnreadable
	}
	argvs := make([]string, len(shell.ForegroundProcesses))
	for i, p := range shell.ForegroundProcesses {
		argvs[i] = p.Command()
	}
	version, ok := memproc.MuseVersionOf(argvs)
	if !ok {
		return nil, nil
	}
	return &version, nil
}

func (c *core) museShells(ctx context.Context, run db.Run, pane string) (uint32, bool) {
	shell, err := c.musePaneShell(ctx, run, pane)
	if err != nil || shell.ShellPID == nil || c.rt.PaneProbe == nil {
		return 0, false
	}
	var host string
	if err := c.store.Read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, run.BotID)
		return err
	}); err != nil {
		return 0, false
	}
	pid := int32(*shell.ShellPID)
	tree, err := c.rt.PaneProbe.ShellTree(ctx, host, pid)
	if err != nil {
		return 0, false
	}
	return memproc.MuseBackgroundShells(tree, pid)
}

func (c *core) recheckMuseJobs(ctx context.Context, run db.Run) {
	if n, ok := c.bgCounts.Known(run.ID); !ok || n == 0 {
		return
	}
	if observer := c.livesweep.observer; observer != nil && observer.Jobs != nil {
		observer.Jobs.Refresh(ctx, run, muse.Kind, liveIO{c}.ReadVisible)
	}
}
