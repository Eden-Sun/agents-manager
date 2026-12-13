package resumegate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	VerifyWindow = 120 * time.Second
	UnblockGrace = 60 * time.Second

	GiveUpSQL = `UPDATE runs SET resume_outcome = 'unverified'
          WHERE id = ? AND resume_outcome IS NULL AND resume_session_id IS NOT NULL`
)

var ErrMissingDeps = errors.New("resumegate: missing deps")

type GateKind int

const (
	Open GateKind = iota
	Waiting
	Expired
)

type Gate struct {
	Kind     GateKind
	Expected string
	Left     time.Duration
}

type Messages interface {
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
}

type Deps struct {
	Store    *db.CoreStore
	Clock    ports.Clock
	Messages Messages
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Clock == nil || d.Messages == nil {
		return nil, ErrMissingDeps
	}
	return &Service{d: d}, nil
}

func since(from string, now time.Time) (time.Duration, bool) {
	t, ok := rstime.ParseRFC3339(from)
	if !ok {
		return 0, false
	}
	secs, nanos := t.Split()
	return now.Sub(time.Unix(secs, int64(nanos))), true
}

func remaining(from string, window time.Duration, now time.Time) (time.Duration, bool) {
	elapsed, ok := since(from, now)
	if !ok {
		return 0, false
	}
	left := window - elapsed
	return left, left > 0
}

func Decide(bot db.Bot, run db.Run, now time.Time) Gate {
	if kinds.Harness(bot.Kind) != "claude" || bot.InjectHooks == 0 {
		return Gate{Kind: Open}
	}
	expected := ""
	if run.ResumeSessionID != nil {
		expected = strings.TrimSpace(*run.ResumeSessionID)
	}
	if expected == "" || run.ResumeOutcome != nil {
		return Gate{Kind: Open}
	}
	var left time.Duration
	if d, ok := remaining(run.StartedAt, VerifyWindow, now); ok {
		left = d
	}
	if run.AgentStatus == "blocked" {
		left = max(left, UnblockGrace)
	}
	if run.AgentStatusSince != nil {
		if d, ok := remaining(*run.AgentStatusSince, UnblockGrace, now); ok {
			left = max(left, d)
		}
	}
	if left > 0 {
		return Gate{Kind: Waiting, Expected: expected, Left: left}
	}
	return Gate{Kind: Expired, Expected: expected}
}

func waitedSecs(startedAt string, now time.Time) uint64 {
	elapsed, ok := since(startedAt, now)
	if !ok || elapsed < 0 {
		return uint64(VerifyWindow / time.Second)
	}
	return uint64(elapsed / time.Second)
}

func Note(expected string, waited uint64) string {
	return fmt.Sprintf("⚠️ 用 `--resume` 接回原本的對話（session `%s`）之後，%d 秒內沒有收到 claude 回報的 session，"+
		"確認不了接回的是不是同一段。排隊的訊息照常送出；之後如果回報的 session 對不上，會再另外提醒。", expected, waited)
}

func (s *Service) Gate(ctx context.Context, bot db.Bot, run db.Run, conv string) Gate {
	now := s.d.Clock.Now()
	g := Decide(bot, run, now)
	if g.Kind != Expired {
		return g
	}
	if err := s.giveUp(ctx, bot, run, conv, g.Expected, waitedSecs(run.StartedAt, now)); err != nil {
		slog.Warn("could not record the unverified resume", "bot", bot.Name, "run", run.ID, "error", err)
	}
	return Gate{Kind: Open}
}

func (s *Service) Check(ctx context.Context, bot db.Bot, run db.Run, conv string) (string, time.Duration, bool) {
	g := s.Gate(ctx, bot, run, conv)
	return g.Expected, g.Left, g.Kind == Waiting
}

func (s *Service) giveUp(ctx context.Context, bot db.Bot, run db.Run, conv, expected string, waited uint64) error {
	var msg *db.Message
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, GiveUpSQL, run.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, Role: "system", Content: Note(expected, waited), Source: "system"})
		if err != nil {
			return err
		}
		msg = &m
		return nil
	})
	if err != nil || msg == nil {
		return err
	}
	s.d.Messages.EmitMessageAdded(ctx, ports.BotID(bot.ID), *msg)
	slog.Warn("resume was never confirmed; released the prompt gate as a deliberate fallback", "bot", bot.Name, "run", run.ID, "expected", expected)
	return nil
}
