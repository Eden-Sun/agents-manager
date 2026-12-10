package runwire

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/blockedreason"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const sqlBotKind = "SELECT kind FROM bots WHERE id = ?"

func (b *Base) botKind(ctx context.Context, botID string) (string, bool) {
	var kind string
	found := false
	err := b.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlBotKind, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			return rows.Scan(&kind)
		}
		return rows.Err()
	})
	return kind, err == nil && found
}

func (b *Base) readRunPane(ctx context.Context, run db.Run, pane string) (string, bool) {
	return b.readRunPaneLines(ctx, run, pane, 80)
}

func (b *Base) readRunPaneLines(ctx context.Context, run db.Run, pane string, lines uint32) (string, bool) {
	if b.RT.RunPaneReader == nil {
		return "", false
	}
	var session *ports.SessionID
	if run.HerdrSession != nil {
		s := ports.SessionID(*run.HerdrSession)
		session = &s
	}
	screen, err := b.RT.RunPaneReader.ReadRunPane(ctx, ports.BotID(run.BotID), session, pane, ports.PaneReadVisible, lines)
	if err != nil || screen == nil {
		return "", false
	}
	return *screen, true
}

func (b *Base) BlockedReasons() *blockedreason.Tracker {
	return blockedreason.New(blockedreason.Deps{
		BotKind:  b.botKind,
		ReadPane: b.readRunPane,
		EmitBotStatus: func(ctx context.Context, bot string) {
			if err := b.botStatus(ctx, ports.BotID(bot)); err != nil {
				slog.Debug("blocked reason: bot status not emitted", "bot", bot, "error", err)
			}
		},
	}, blockedreason.Sources{})
}
