package stop

import (
	"context"
	"log/slog"

	captureclaude "github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

func (s *Service) settleStuckStatus(ctx context.Context, bot db.Bot, sentTo *client) (string, bool) {
	fresh, err := s.activeRun(ctx, bot.ID)
	if err != nil || fresh == nil {
		return "", false
	}
	status := fresh.AgentStatus
	if fresh.State != "running" || fresh.EndedAt != nil || (status != "working" && status != "blocked" && status != "unknown") {
		return status, false
	}
	pane := trimmed(fresh.PaneID)
	if pane == "" || sentTo == nil {
		return status, false
	}
	live, err := s.inFlight(ctx, fresh.ID)
	if err != nil || live != nil {
		return status, false
	}
	read, err := sentTo.readStyled(ctx, pane)
	if err != nil || read.PaneID != pane || read.Source != string(scanSource) {
		return status, false
	}
	plain := composer.StripANSI(read.Text)
	if tuiprompts.ScreenHasAnswerablePrompt(plain) || screenStillBusy(bot.Kind, plain) {
		return status, false
	}
	idle := composer.PaneAwaitsInput(bot.Kind, plain)
	if kinds.Harness(bot.Kind) == "claude" {
		idle = idle || captureclaude.ComposerVisible(plain)
	}
	if !idle {
		return status, false
	}
	settled := false
	err = s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
		res, err := q.ExecContext(ctx, `UPDATE runs SET agent_status='idle' WHERE id=? AND state='running' AND ended_at IS NULL
			AND agent_status=? AND agent_status_since IS ?`, fresh.ID, fresh.AgentStatus, fresh.AgentStatusSince)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		settled = err == nil && n == 1
		return err
	})
	if err != nil {
		slog.Warn("abort: could not settle the stuck run status", "bot", bot.Name, "run", fresh.ID, "error", err)
		return status, false
	}
	if !settled {
		return status, false
	}
	slog.Info("abort settled a stuck run status to idle", "bot", bot.Name, "run", fresh.ID, "from", status)
	if s.d.ForgetBlocked != nil {
		s.d.ForgetBlocked(fresh.ID, bot.ID)
	}
	s.notify(ctx, bot.ID)
	if s.d.FlushQueued != nil {
		s.d.FlushQueued(bot.ID)
	}
	return "idle", true
}

func screenStillBusy(kind, plain string) bool {
	switch {
	case kinds.Harness(kind) == "claude":
		return captureclaude.NewParser().StillBusy(plain)
	case kind == "muse":
		return composer.MuseStillBusy(plain)
	}
	return false
}
