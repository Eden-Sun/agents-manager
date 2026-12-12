package agyauth

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/loginprompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

const kind = "agy"

var _ loginprompt.AgyAuth = (*Service)(nil)

type Deps struct {
	Agy             func() *rq.AgyDeps
	BillingIdentity func(ctx context.Context, bot db.Bot) (*string, error)
	Identity        func(ctx context.Context, host, name string) *ports.IdentityInfo
	Emit            func(ctx context.Context, kind string, payload map[string]any)
	Push            func(ctx context.Context, host, kind, identity string)
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Agy == nil || d.BillingIdentity == nil || d.Identity == nil || d.Emit == nil || d.Push == nil {
		return nil, errors.New("agyauth: missing dependency")
	}
	return &Service{d: d}, nil
}

func (s *Service) OnTurnAuthFailure(ctx context.Context, bot db.Bot, fence ports.HostFence) {
	agy := s.d.Agy()
	if agy == nil {
		slog.Warn("agy quota runner is not wired; logout not recorded", "bot", bot.Name)
		return
	}
	host := fence.HostID
	identity, err := s.d.BillingIdentity(ctx, bot)
	if err != nil {
		identity = bot.Identity
	}
	if identity != nil && strings.TrimSpace(*identity) != "" {
		info := s.d.Identity(ctx, host, *identity)
		if info == nil || info.Kind != kind {
			slog.Info("agy turn failed on authentication with an identity this host does not know; not marking any account", "bot", bot.Name, "host", host, "identity", *identity)
			return
		}
		if !qm.IdentitySharesDefault(kind, info.Env) {
			name := info.Name
			s.mark(ctx, *agy, bot, fence, qm.QuotaKey(host, qm.QuotaBaseDefaultAware(kind, &name, false)), name, func(ctx context.Context) bool {
				return agy.RecordIdentityLogin(ctx, host, name, fence, false)
			})
			return
		}
	}
	key := qm.QuotaKey(host, kind)
	s.mark(ctx, *agy, bot, fence, key, "", func(ctx context.Context) bool {
		agy.AuthDenied.Note(key, fence, rq.AgyAuthDeniedCooldown)
		changed := agy.SetLoggedInQuiet(ctx, host, fence, false)
		return agy.Errors.Set(host, nil) || changed
	})
}

func (s *Service) mark(ctx context.Context, agy rq.AgyDeps, bot db.Bot, fence ports.HostFence, key, identity string, record func(context.Context) bool) {
	host := fence.HostID
	changed, had := false, false
	ran, err := agy.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		changed = record(ctx)
		_, had = agy.Store.Get(key)
		agy.Store.Forget(key)
		return nil
	})
	if err != nil || !ran {
		slog.Info("agy turn failed on authentication after its host changed; ignored", "bot", bot.Name, "host", host, "identity", identity, "error", err)
		return
	}
	if had {
		s.d.Emit(ctx, "quota_updated", map[string]any{"kind": key, "host": host, "quota": nil})
	}
	if changed {
		agy.EmitHostChanged(ctx, fence)
		s.d.Push(ctx, host, kind, identity)
	}
	slog.Info("agy turn failed on authentication; marking the account logged out", "bot", bot.Name, "host", host, "identity", identity)
}
