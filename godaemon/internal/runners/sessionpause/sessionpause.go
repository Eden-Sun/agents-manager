package sessionpause

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/dangerousrm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/sessionpaused"
)

const (
	Settle     = 800 * time.Millisecond
	AfterClose = 5 * time.Second
	readLines  = 80
)

type Deps struct {
	Store                *db.CoreStore
	Clock                ports.Clock
	Tasks                ports.BgTasks
	Lifetime             context.Context
	Marks                *sessionpaused.Tracker
	ReadVisible          func(ctx context.Context, run db.Run, lines uint32) (string, bool)
	ToolConfirmation     func(run ports.RunID) bool
	EmitBotStatus        func(ctx context.Context, bot string)
	FlushQueued          func(bot ports.BotID)
	ComposerIdle         func(run db.Run)
	CloseAfterMenuClosed func(ctx context.Context, run ports.RunID, turn ports.TurnID) (ports.TurnID, bool)
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Clock == nil || d.Tasks == nil || d.Lifetime == nil || d.Marks == nil || d.ReadVisible == nil || d.ToolConfirmation == nil ||
		d.EmitBotStatus == nil || d.FlushQueued == nil || d.ComposerIdle == nil || d.CloseAfterMenuClosed == nil {
		return nil, errors.New("sessionpause: missing dependency")
	}
	return &Service{d: d}, nil
}

func (s *Service) OnIdle(run db.Run) {
	s.d.Tasks.Go(s.d.Lifetime, "session paused observe", func(ctx context.Context) {
		if err := s.d.Clock.Sleep(ctx, Settle); err != nil {
			return
		}
		var now *db.Run
		if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
			now, err = db.Fetch[db.Run](ctx, q, run.ID)
			return err
		}); err != nil || now == nil {
			return
		}
		s.Observe(ctx, *now)
	})
}

func (s *Service) Observe(ctx context.Context, run db.Run) {
	var bot *db.Bot
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	}); err != nil || bot == nil || (bot.Kind != "claude" && bot.Kind != "agy") {
		return
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return
	}
	screen, ok := s.d.ReadVisible(ctx, run, readLines)
	if !ok {
		return
	}
	if bot.Kind == "claude" {
		s.apply(ctx, run, tuiprompts.IsSessionPausedMenu(screen), nil)
		return
	}
	dialog, open := agyscreen.BlockingDialog(screen)
	if !open && s.d.ToolConfirmation(run.ID) {
		dialog, open = agyscreen.Permission, true
	}
	if !open {
		s.apply(ctx, run, false, nil)
		return
	}
	label := dialog.Label()
	s.apply(ctx, run, true, &label)
}

func (s *Service) casStatus(ctx context.Context, run db.Run, expected, next string) (bool, error) {
	moved := false
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, dangerousrm.CasStatusSQL, next, run.ID, run.BotID, run.PaneID, expected)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		moved = n == 1
		return err
	})
	return moved && err == nil, err
}

func (s *Service) apply(ctx context.Context, run db.Run, open bool, label *string) {
	if open {
		s.block(ctx, run, label)
		return
	}
	prev, epoch, ok := s.d.Marks.Forced(run.ID)
	if !ok {
		return
	}
	slog.Info("Session paused 選單關掉了", "run", run.ID, "bot", run.BotID)
	var paused *db.Turn
	if prev == "idle" {
		if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
			paused, err = db.InFlightTurn(ctx, q, run.ID)
			return err
		}); err != nil {
			slog.Warn("Session paused 選單關閉時讀取 in-flight turn 失敗，不排快關計時器", "run", run.ID, "error", err)
			paused = nil
		}
	}
	restored, err := s.casStatus(ctx, run, "blocked", prev)
	if err != nil {
		slog.Warn("Session paused 還原寫入失敗，下一輪巡邏重試", "run", run.ID, "bot", run.BotID, "error", err)
		return
	}
	s.d.Marks.Retire(run.ID, epoch)
	if !restored {
		return
	}
	s.d.EmitBotStatus(ctx, run.BotID)
	s.d.FlushQueued(run.BotID)
	if prev == "idle" {
		s.d.ComposerIdle(run)
	}
	if paused != nil {
		s.closeLater(run.ID, paused.ID)
	}
}

func (s *Service) block(ctx context.Context, run db.Run, label *string) {
	if run.AgentStatus == "blocked" {
		return
	}
	prev := run.AgentStatus
	if marked, err := s.casStatus(ctx, run, prev, "blocked"); err != nil || !marked {
		return
	}
	s.d.Marks.RecordForced(run.ID, prev, label)
	args := []any{"run", run.ID, "bot", run.BotID}
	if label != nil {
		args = append(args, "dialog", *label)
	}
	slog.Warn("停在等人回答的選單／對話框：補標 blocked，等使用者自己選（不自動按）", args...)
	s.d.EmitBotStatus(ctx, run.BotID)
}

func (s *Service) closeLater(run ports.RunID, turn ports.TurnID) {
	s.d.Tasks.Go(s.d.Lifetime, "session paused close", func(ctx context.Context) {
		if err := s.d.Clock.Sleep(ctx, AfterClose); err != nil {
			return
		}
		if closed, ok := s.d.CloseAfterMenuClosed(ctx, run, turn); ok {
			slog.Info("Session paused 選單關掉、沒有回覆：直接收掉這個回合", "run", run, "turn", closed)
		}
	})
}
