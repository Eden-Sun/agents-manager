package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"

	apibuildslots "github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildslots"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildslots"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/dboptimize"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/dbpool"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/historyretention"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/remotepurge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/remotetrash"
)

const (
	defaultSessionLoopName  = "default-session-poller"
	remotePurgeLoopName     = "remote-purge"
	buildSweeperLoopName    = "build-scheduler-sweeper"
	buildCountsPushLoopName = "build-counts-push"
	dbOptimizeLoopName      = "db-optimize"
	dbPoolLoopName          = "db-pool"
	retentionLoopName       = historyretention.LoopName

	stepDefaultSession = 185
)

func wireRunnersMemstat(c *core) {
	c.loops = append(c.loops, loop{name: memproc.MemstatLoopName, restartable: true, run: func(ctx context.Context) {
		memproc.NewMemstatLoop(c.misc.mem).Run(ctx)
	}})
}

func wireRunnersDB(c *core) error {
	dir := c.dataRoot()
	if !c.opts.live {
		dir = filepath.Join(dir, c.shadowWork)
	}
	owner, err := db.OpenMaintenance(dir)
	if err != nil {
		return err
	}
	c.run.maintenance = owner
	c.onShutdown = append(c.onShutdown, func() {
		if err := owner.Close(); err != nil {
			slog.Warn("關機：DB 維護連線關閉失敗", "error", err)
		}
	})
	c.loops = append(c.loops,
		loop{name: dbPoolLoopName, restartable: true, run: dbpool.New(c.conn, c.log).Run},
		loop{name: dbOptimizeLoopName, restartable: true, run: dboptimize.New(owner, c.log).Run},
		loop{name: retentionLoopName, restartable: true, run: historyretention.NewSweeper(c.rt.Clock, c.store).Run},
	)
	return nil
}

func wireRunnersBuilds(c *core) {
	home, err := os.UserHomeDir()
	var counts *buildcounts.Snapshotter
	if c.rt.Mode == ports.ModeLive {
		counts = buildcounts.New(c.store, c.dataRoot(), c.configPath(), home, err == nil)
		apibuildslots.Configure(counts)
		c.onShutdown = append(c.onShutdown, apibuildslots.Reset)
	} else {
		counts = buildcounts.NewShadow(c.store, c.dataRoot(), c.configPath(), home, err == nil)
	}
	listeners := func() int {
		if c.events.ws == nil {
			return 0
		}
		return c.events.ws.Connections()
	}
	pusher := buildslots.NewPusher(c.rt.Clock, listeners, counts.Snapshot, c.bus)
	c.loops = append(c.loops,
		loop{name: buildSweeperLoopName, restartable: true, run: buildslots.NewSweeper(c.rt.Clock, c.store, &buildcounts.SlotLock).Run},
		loop{name: buildCountsPushLoopName, restartable: true, run: pusher.Run},
	)
}

func wireRunnersDefaultSession(c *core) {
	sync := c.lcRun.run.SyncDefault
	c.recover = append(c.recover, step{order: stepDefaultSession, name: "default session sync", run: func(ctx context.Context) error {
		if c.hosts.sessions.LocalSession == hostwire.DefaultSession {
			return nil
		}
		if err := sync(ctx); err != nil {
			slog.Debug("initial default session sync skipped", "session", hostwire.DefaultSession, "error", err)
		}
		return nil
	}})
	c.loops = append(c.loops, loop{name: defaultSessionLoopName, restartable: true, run: lcaux.DefaultSessionPoller{Clock: c.rt.Clock, Sync: sync}.Run})
}

type purgeHosts struct{ c *core }

func (h purgeHosts) IsSharedHost(_ context.Context, host ports.HostID) bool {
	shared, err := h.c.sharedHost(host)
	if err != nil {
		slog.Warn("shared host flag unreadable; leaving its remote bot directories alone", "host", host, "error", err)
		return true
	}
	return shared
}

func (h purgeHosts) ConnectedRemoteHosts(ctx context.Context) []ports.HostID {
	var out []ports.HostID
	for _, name := range h.c.connectedHosts(ctx) {
		if name != hosts.LocalHost {
			out = append(out, name)
		}
	}
	return out
}

func wireRunnersRemotePurge(c *core) {
	c.run.remoteTrash = remotetrash.New(remotetrash.Deps{
		Store: c.store, Locks: c.rt.BotLock, Hosts: c.hosts.auth, Exec: c.rt.HostExec, Clock: c.rt.Clock,
		Instance: c.lcRun.run.Base.Instance,
	})
	purge := remotepurge.New(remotepurge.Deps{
		Store: c.store, Locks: c.rt.BotLock, Hosts: purgeHosts{c}, Trash: c.run.remoteTrash, Purger: c.lcRun.purger, Clock: c.rt.Clock,
	})
	c.run.remotePurge = purge
	c.hosts.conns.peers.BeforeTighten = func(ctx context.Context, host string) {
		purge.SpawnSweep(ctx, runnerSpawner{c}, host)
	}
	c.loops = append(c.loops, loop{name: remotePurgeLoopName, restartable: true, run: purge.Run})
}
