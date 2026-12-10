package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexmigration"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (r *Run) codexMigration() *codexmigration.Tracker {
	b := r.Base
	return codexmigration.New(codexmigration.Deps{
		Store:   b.Store,
		BotKind: b.botKind,
		ReadPane: func(ctx context.Context, run db.Run, pane string) (string, bool) {
			return b.readRunPaneLines(ctx, run, pane, 80)
		},
		InsertSystem: func(ctx context.Context, conv, content string) error {
			_, err := (LateMessages{B: b}).Insert(ctx, messages.NewMessage{ConversationID: conv, Role: "system", Content: content, Source: "system"})
			return err
		},
		EmitBotStatus:  r.Blocked.Deps.EmitBotStatus,
		OnChildBlocked: r.OnChildBlocked,
		ForgetChild:    r.AlertState.Forget,
		FlushQueued:    func(bot string) { (LateQueue{B: b}).ScheduleFlushQueued(ports.BotID(bot)) },
		Go:             b.RT.BgTasks.Go,
		Sleep:          b.RT.Clock.Sleep,
	})
}
