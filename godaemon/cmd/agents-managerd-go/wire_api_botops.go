package main

import (
	"context"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/botops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

type botOpsStarter struct {
	start *start.Service
	stop  *stop.Service
}

func (s botOpsStarter) RunAlive(ctx context.Context, run db.Run) bool {
	return s.stop.RunAlive(ctx, run)
}

func (s botOpsStarter) RestartStart(ctx context.Context, botID ports.BotID, opts ports.StartOpts, fence *ports.HostFence) (ports.RunID, error) {
	return s.start.RestartStart(ctx, botID, opts, fence)
}

type apiAnswerNotes struct{ c *core }

func (n apiAnswerNotes) InsertSystemNote(ctx context.Context, conversation, text string) error {
	_, err := n.c.lcSend.peers.Messages.Insert(ctx, messages.NewMessage{ConversationID: conversation, Role: "system", Content: text, Source: "system"})
	return err
}

type botOpsPanes struct{ c *core }

func (p botOpsPanes) MovePaneToOwnTab(ctx context.Context, botID ports.BotID) error {
	if p.c.rt.Mode != ports.ModeLive {
		return p.c.outbound.guard("pane.move_to_tab")
	}
	return p.c.lcRun.stop.MovePaneToOwnTab(ctx, botID)
}

func wireAPIBotOps(c *core) error {
	for _, gate := range []func() error{c.botOpsRestoreGate, func() error { return c.apiRunGate() }} {
		if err := gate(); err != nil {
			return err
		}
	}
	home, _ := os.UserHomeDir()
	if err := botops.Configure(botops.Runtime{
		Store: c.store, Tasks: c.rt.BgTasks, Locks: c.rt.BotLock, Config: c.hosts.project, Emit: c.apiEmit,
		RefuseHandedOff: runwire.StopRuntime{B: c.lcRun.run.Base}.RefuseHandedOff,
		RevokeShare:     func(ctx context.Context, bot string) error { return admin.RevokeBotShare(ctx, c.share.keep, bot) },
		InsertSystemNote: func(ctx context.Context, conversation, text string) error {
			_, err := c.lcSend.peers.Messages.Insert(ctx, messages.NewMessage{ConversationID: conversation, Role: "system", Content: text, Source: "system"})
			return err
		},
		RestoreRemote: c.run.remoteTrash.RestoreFor,
		Starter:       botOpsStarter{start: c.lcRun.start, stop: c.lcRun.stop},
		Restarts:      c.run.reconcile.restart, Intents: c.run.intents, Spawns: c.run.spawnGate, Panes: botOpsPanes{c},
		Files: botops.Files{
			DataDir: c.rt.RuntimeMeta.DataDir(), Home: home, BotDir: c.rt.RuntimeMeta.BotDir, Allow: c.transcriptWriteAllowed,
		},
		LifecycleGate: c.botOpsLifecycleGate, RotateGate: c.botOpsRotateGate, PaneGate: c.botOpsPaneGate, RestoreGate: c.botOpsRestoreGate,
	}); err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, botops.Reset)
	return nil
}

func (c *core) botOpsLifecycleGate() error {
	if c.lcSend.peers.Messages == nil {
		return apiPortMissing("lcSend.peers.Messages")
	}
	if c.run.reconcile.restart == nil {
		return apiPortMissing("reconcile.IntentRecovery")
	}
	return c.apiBotStartGate()
}

func (c *core) botOpsPaneGate() error {
	return firstErr(func() error { return c.apiRunGate() }, c.apiRunAuthGate, c.apiStatusGate)
}

func (c *core) botOpsRestoreGate() error {
	switch {
	case c.run.remoteTrash == nil:
		return apiPortMissing("run.remoteTrash")
	case c.share.keep.Store == nil || c.share.keep.Sites == nil || c.share.keep.Local == nil:
		return apiPortMissing("share.keep")
	}
	return nil
}
