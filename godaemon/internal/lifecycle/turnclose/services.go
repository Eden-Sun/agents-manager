package turnclose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	ErrMissingDeps         = errors.New("turnclose: missing deps")
	ErrLoginPromptUnported = errors.New("login_prompt on_auth_failure／on_turn_ok 尚未移植到 Go")
)

type Fences interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
}

type Logins interface {
	OnAuthFailure(ctx context.Context, bot db.Bot, fence *ports.HostFence) error
	OnTurnOK(ctx context.Context, bot db.Bot, fence *ports.HostFence) error
}

type LimitClearer interface {
	ClearLimitHitForBot(ctx context.Context, bot db.Bot) error
}

type ServicesDeps struct {
	Mode   ports.Mode
	Store  *db.CoreStore
	Fences Fences
	Logins Logins
	Limits LimitClearer
}

type Services struct{ d ServicesDeps }

func NewServices(d ServicesDeps) (*Services, error) {
	if d.Mode == "" || anyNil(d.Store, d.Fences, d.Logins, d.Limits) {
		return nil, ErrMissingDeps
	}
	return &Services{d: d}, nil
}

func anyNil(parts ...any) bool {
	for _, p := range parts {
		if p == nil {
			return true
		}
		v := reflect.ValueOf(p)
		k := v.Kind()
		if (k == reflect.Ptr || k == reflect.Interface || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Slice) && v.IsNil() {
			return true
		}
	}
	return false
}

func (s *Services) PortMode() ports.Mode { return s.d.Mode }

func (s *Services) bot(ctx context.Context, id ports.BotID) (*db.Bot, error) {
	var bot *db.Bot
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, string(id))
		return err
	})
	return bot, err
}

func (s *Services) TurnCloseFence(ctx context.Context, botID ports.BotID) (*ports.HostFence, error) {
	var host string
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, string(botID))
		return err
	}); err != nil {
		return nil, fmt.Errorf("bot %s 的主機讀不到：%w", botID, err)
	}
	return s.d.Fences.Fence(ctx, ports.HostID(host))
}

func (s *Services) withBot(ctx context.Context, botID ports.BotID, fn func(db.Bot) error) error {
	bot, err := s.bot(ctx, botID)
	if err != nil {
		return err
	}
	if bot == nil {
		return nil
	}
	return fn(*bot)
}

func (s *Services) TurnCloseAuthFailure(ctx context.Context, botID ports.BotID, fence *ports.HostFence) error {
	return s.withBot(ctx, botID, func(bot db.Bot) error { return s.d.Logins.OnAuthFailure(ctx, bot, fence) })
}

func (s *Services) TurnCloseOK(ctx context.Context, botID ports.BotID, fence *ports.HostFence) error {
	return s.withBot(ctx, botID, func(bot db.Bot) error { return s.d.Logins.OnTurnOK(ctx, bot, fence) })
}

func (s *Services) TurnCloseClearLimit(ctx context.Context, botID ports.BotID) error {
	return s.withBot(ctx, botID, func(bot db.Bot) error { return s.d.Limits.ClearLimitHitForBot(ctx, bot) })
}

type UnportedLogins struct{}

func (UnportedLogins) OnAuthFailure(context.Context, db.Bot, *ports.HostFence) error {
	return ErrLoginPromptUnported
}

func (UnportedLogins) OnTurnOK(context.Context, db.Bot, *ports.HostFence) error {
	return ErrLoginPromptUnported
}

type BotStatusSink interface {
	BotStatusChanged(ctx context.Context, bot ports.BotID) error
}

type SinkEmitter struct{ Sink BotStatusSink }

func (e SinkEmitter) EmitBotStatus(ctx context.Context, bot ports.BotID) {
	if err := e.Sink.BotStatusChanged(ctx, bot); err != nil {
		slog.Warn("could not publish bot status after compaction ended", "bot_id", bot, "error", err)
	}
}
