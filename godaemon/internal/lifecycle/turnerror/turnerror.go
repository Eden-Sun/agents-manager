package turnerror

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	paneLines       = 200
	failNote        = "CLI 回報這一回合出錯"
	sqlSetTurnError = "UPDATE runs SET turn_error = ? WHERE id = ?"
	sqlHasAnswer    = "SELECT EXISTS(SELECT 1 FROM messages WHERE turn_id = ? AND role = 'assistant')"
	sqlClear        = "UPDATE runs SET turn_error = NULL WHERE id = ? AND turn_error IS NOT NULL"
	sqlLastTurn     = "SELECT id, status, client_request_id FROM turns WHERE run_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1"
)

type Messages interface {
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	TurnChanged(ctx context.Context, turn ports.TurnID) error
}

type Deps struct {
	Store               *db.CoreStore
	Quota               ports.QuotaAccess
	Parser              ports.CaptureParser
	Messages            Messages
	Now                 func() time.Time
	Status              func(ctx context.Context, bot ports.BotID)
	ReadPane            func(ctx context.Context, run db.Run, pane string, lines uint32) (string, bool, error)
	Echoes              func(ctx context.Context, turn ports.TurnID) ([]string, error)
	BillingIdentity     func(ctx context.Context, bot db.Bot) (*string, error)
	Stamp               func(ctx context.Context, bot ports.BotID, identity *string, hit quota.LimitHit) error
	AgyBusyClear        func(ctx context.Context, turn ports.TurnID) error
	NoFiveHour          func(key string) bool
	ClaudeLimitRecorded func(ctx context.Context, bot db.Bot, hit quota.LimitHit)
	HostUTCOffset       func(ctx context.Context, host string) (int32, bool)
	NextReset           func(ctx context.Context, bot db.Bot) *string
}

type Service struct {
	d    Deps
	mu   sync.Mutex
	owed map[string]mark
}

func New(d Deps) *Service { return &Service{d: d, owed: map[string]mark{}} }

type LastTurn struct {
	ID              string
	Status          string
	ClientRequestID *string
}

func LastTurnOfRun(ctx context.Context, q db.CoreConn, runID string) (*LastTurn, error) {
	rows, err := q.QueryContext(ctx, sqlLastTurn, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var t LastTurn
	if err := rows.Scan(&t.ID, &t.Status, &t.ClientRequestID); err != nil {
		return nil, err
	}
	return &t, rows.Err()
}

func (s *Service) Capture(ctx context.Context, botID, expectedRunID string) (bool, error) {
	var run *db.Run
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	}); err != nil {
		return false, err
	}
	if run == nil || run.ID != expectedRunID || run.PaneID == nil {
		return false, nil
	}
	screen, ok, err := s.d.ReadPane(ctx, *run, *run.PaneID, paneLines)
	if err != nil || !ok {
		return false, err
	}
	line, ok := classify.APIErrorLine(screen)
	if !ok {
		return false, nil
	}
	if run.TurnError != nil && *run.TurnError == line {
		return false, nil
	}
	var bot *db.Bot
	var turn *LastTurn
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil || bot == nil {
			return err
		}
		turn, err = LastTurnOfRun(ctx, q, run.ID)
		return err
	}); err != nil {
		return false, err
	}
	if bot == nil {
		return false, nil
	}
	conversationID, err := db.EnsureConversationID(ctx, s.d.Store, botID)
	if err != nil {
		return false, err
	}
	var partial *string
	if bot.Kind == "codex" && turn != nil {
		sent, err := s.d.Echoes(ctx, ports.TurnID(turn.ID))
		if err != nil {
			slog.Debug("partial Codex reply could not be matched to its prompt", "turn", turn.ID, "error", err)
		} else if reply, ok := poller.CodexPartialReply(s.d.Parser, screen, sent); ok {
			partial = &reply
		}
	}

	var marked error
	if classify.IsQuotaLimit(line) {
		switch bot.Kind {
		case "claude":
			marked = s.MarkClaudeLimitHit(ctx, *bot, line)
		case "agy":
			marked = s.MarkAgyLimitHit(ctx, *bot, line)
		}
	}

	var added []db.Message
	var failed *string
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		added, failed = nil, nil
		if _, err := q.ExecContext(ctx, sqlSetTurnError, line, run.ID); err != nil {
			return err
		}
		var turnID *string
		if turn != nil {
			turnID = &turn.ID
		}
		if turn != nil && partial != nil {
			has, err := hasAnswer(ctx, q, turn.ID)
			if err != nil {
				return err
			}
			if !has {
				m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conversationID, TurnID: turnID, Role: "assistant",
					Content: *partial, Source: "terminal_fallback", Incomplete: true, Snapshot: &screen})
				if err != nil {
					return err
				}
				added = append(added, m)
			}
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conversationID, TurnID: turnID, Role: "system",
			Content: line, Source: "system", Incomplete: true, Snapshot: &screen})
		if err != nil {
			return err
		}
		added = append(added, m)
		if turn != nil && turn.Status == "in_flight" {
			res, err := turnctl.FailOn(ctx, q, turn.ID, turnctl.DeliveryKeep, failNote)
			if err != nil {
				return err
			}
			if res.Kind == turnctl.Applied {
				failed = &turn.ID
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if failed != nil {
		if err := s.d.AgyBusyClear(ctx, ports.TurnID(*failed)); err != nil {
			slog.Warn("could not clear the agy busy evidence of a turn cut short", "bot", botID, "turn", *failed, "error", err)
		}
	}
	slog.Warn("turn cut short by an API error", "bot", botID, "run", run.ID, "error", line)
	for _, m := range added {
		s.d.Messages.EmitMessageAdded(ctx, ports.BotID(botID), m)
	}
	if failed != nil {
		if err := s.d.Messages.TurnChanged(ctx, ports.TurnID(*failed)); err != nil {
			return false, err
		}
	}
	s.d.Status(ctx, ports.BotID(botID))
	if marked != nil {
		return false, marked
	}
	return true, nil
}

func hasAnswer(ctx context.Context, q db.CoreConn, turnID string) (bool, error) {
	rows, err := q.QueryContext(ctx, sqlHasAnswer, turnID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var has bool
	if rows.Next() {
		if err := rows.Scan(&has); err != nil {
			return false, err
		}
	}
	return has, rows.Err()
}

func (s *Service) Clear(ctx context.Context, runID, botID string) error {
	var changed int64
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlClear, runID)
		if err != nil {
			return err
		}
		changed, err = res.RowsAffected()
		return err
	})
	if err != nil {
		slog.Warn("the previous turn's error could not be cleared; retrying while this turn runs", "run", runID, "error", err)
		return err
	}
	if changed > 0 {
		s.d.Status(ctx, ports.BotID(botID))
	}
	return nil
}

func (s *Service) ClearTurnError(ctx context.Context, run ports.RunID, bot ports.BotID) error {
	return s.Clear(ctx, string(run), string(bot))
}

func (s *Service) botHost(ctx context.Context, botID string) (host string, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) error {
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	return host, err
}

func (s *Service) activeRun(ctx context.Context, botID string) (run *db.Run, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) error {
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return run, err
}

func (s *Service) RunningModel(ctx context.Context, bot db.Bot) *string {
	run, err := s.activeRun(ctx, bot.ID)
	if err != nil {
		slog.Warn("cannot read the running model; treating it as unknown", "bot", bot.ID, "error", err)
		return nil
	}
	model := bot.Model
	if run != nil && run.RuntimeModel != nil {
		model = run.RuntimeModel
	}
	if model == nil || strings.TrimSpace(*model) == "" {
		return nil
	}
	return model
}
