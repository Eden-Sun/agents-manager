package events

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/sessionpaused"
)

const (
	pauseSettle     = 800 * time.Millisecond
	pauseAfterClose = 5 * time.Second

	sqlPauseCAS = "UPDATE runs SET agent_status=? WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running') AND agent_status=?"
)

type SessionPauseDeps struct {
	Store     *db.CoreStore
	Clock     ports.Clock
	Tasks     ports.BgTasks
	Lifetime  context.Context
	Marks     *sessionpaused.Tracker
	Read      func(ctx context.Context, run db.Run) (screen string, ok bool)
	AgyDialog func(run db.Run, screen string) (label *string, open, readable bool)
	EmitBot   func(ctx context.Context, bot string)
	Flush     func(bot string)
	Composer  ComposerDraftWatch
	CloseTurn func(ctx context.Context, runID ports.RunID, turn ports.TurnID) (ports.TurnID, bool)
}

type SessionPause struct{ d SessionPauseDeps }

var _ SessionPauser = (*SessionPause)(nil)

func NewSessionPause(d SessionPauseDeps) (*SessionPause, error) {
	if d.Store == nil || d.Clock == nil || d.Tasks == nil || d.Lifetime == nil || d.Marks == nil || d.Read == nil ||
		d.AgyDialog == nil || d.EmitBot == nil || d.Flush == nil || d.Composer == nil || d.CloseTurn == nil {
		return nil, errors.New("session pause: every dependency is required")
	}
	return &SessionPause{d: d}, nil
}

func (s *SessionPause) OnIdle(run db.Run) {
	s.d.Tasks.Go(s.d.Lifetime, "session paused on idle", func(ctx context.Context) {
		if s.d.Clock.Sleep(ctx, pauseSettle) != nil {
			return
		}
		if cur, err := (Store{S: s.d.Store}).RunByID(ctx, run.ID); err == nil && cur != nil {
			s.Observe(ctx, *cur)
		}
	})
}

func (s *SessionPause) Observe(ctx context.Context, run db.Run) {
	kind, err := Store{S: s.d.Store}.BotKind(ctx, run.BotID)
	if err != nil || ((kind != "claude" && kind != kinds.MuseClaude) && kind != "agy") {
		return
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return
	}
	screen, ok := s.d.Read(ctx, run)
	if !ok {
		return
	}
	if (kind == "claude" || kind == kinds.MuseClaude) {
		s.settle(ctx, run, tuiprompts.IsSessionPausedMenu(screen), nil)
		return
	}
	if label, open, readable := s.d.AgyDialog(run, screen); readable {
		s.settle(ctx, run, open, label)
	}
}

func (s *SessionPause) cas(ctx context.Context, run db.Run, expected, next string) (bool, error) {
	var n int64
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlPauseCAS, next, run.ID, run.BotID, run.PaneID, expected)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n == 1, err
}

func (s *SessionPause) settle(ctx context.Context, run db.Run, open bool, label *string) {
	if open {
		s.block(ctx, run, label)
		return
	}
	prev, epoch, forced := s.d.Marks.Forced(run.ID)
	if !forced {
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
	restored, err := s.cas(ctx, run, "blocked", prev)
	if err != nil {
		slog.Warn("Session paused 還原寫入失敗，下一輪巡邏重試", "run", run.ID, "bot", run.BotID, "error", err)
		return
	}
	s.d.Marks.Retire(run.ID, epoch)
	if !restored {
		return
	}
	s.d.EmitBot(ctx, run.BotID)
	s.d.Flush(run.BotID)
	if prev == "idle" {
		s.d.Composer.OnIdle(run)
	}
	if paused != nil {
		s.closeLater(run.ID, paused.ID)
	}
}

func (s *SessionPause) block(ctx context.Context, run db.Run, label *string) {
	prev := run.AgentStatus
	if prev == "blocked" {
		return
	}
	if marked, err := s.cas(ctx, run, prev, "blocked"); err != nil || !marked {
		return
	}
	s.d.Marks.RecordForced(run.ID, prev, label)
	dialog := ""
	if label != nil {
		dialog = *label
	}
	slog.Warn("停在等人回答的選單／對話框：補標 blocked，等使用者自己選（不自動按）", "run", run.ID, "bot", run.BotID, "dialog", dialog)
	s.d.EmitBot(ctx, run.BotID)
}

func (s *SessionPause) closeLater(runID, turnID string) {
	s.d.Tasks.Go(s.d.Lifetime, "session paused turn close", func(ctx context.Context) {
		if s.d.Clock.Sleep(ctx, pauseAfterClose) != nil {
			return
		}
		if turn, ok := s.d.CloseTurn(ctx, runID, turnID); ok {
			slog.Info("Session paused 選單關掉、沒有回覆：直接收掉這個回合", "run", runID, "turn", turn)
		}
	})
}
