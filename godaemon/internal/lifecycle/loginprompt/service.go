package loginprompt

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/loginline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

var ErrMissingDeps = errors.New("loginprompt: missing deps")

type HostGate interface {
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
}

type KnownIdentities interface {
	IdentityKnown(host, identity string) bool
}

type HostEvents interface {
	HostChanged(ctx context.Context, fence ports.HostFence)
}

type AuthPush interface {
	SpawnAuthPush(ctx context.Context, host, kind, identity string)
	ClearAuthPush(host, kind, identity string)
	ClearAuthPushAllKinds(host, identity string)
}

type Recheck interface {
	RecheckIdentityLogin(ctx context.Context, host, identity string, fence ports.HostFence)
}

type AgyAuth interface {
	OnTurnAuthFailure(ctx context.Context, bot db.Bot, fence ports.HostFence)
}

type Deps struct {
	Store      *db.CoreStore
	Registry   *Registry
	Hosts      HostGate
	Identities KnownIdentities
	Events     HostEvents
	Push       AuthPush
	Recheck    Recheck
	Agy        AgyAuth
	Tasks      ports.BgTasks
	Lifetime   context.Context

	OnPhone func(bot string) bool
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	for _, p := range []any{d.Store, d.Registry, d.Hosts, d.Identities, d.Events, d.Push, d.Recheck, d.Agy, d.Tasks, d.Lifetime} {
		if isNil(p) {
			return nil, ErrMissingDeps
		}
	}
	return &Service{d: d}, nil
}

func isNil(p any) bool {
	if p == nil {
		return true
	}
	v := reflect.ValueOf(p)
	k := v.Kind()
	return (k == reflect.Ptr || k == reflect.Interface || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Slice) && v.IsNil()
}

func (s *Service) Registry() *Registry { return s.d.Registry }

func (s *Service) turnIdentity(ctx context.Context, bot db.Bot) (string, bool) {
	var identity *string
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		identity, err = quota.BillingIdentity(ctx, q, bot)
		return err
	})
	if err != nil {
		identity = bot.Identity
	}
	if identity == nil || strings.TrimSpace(*identity) == "" {
		return "", false
	}
	return *identity, true
}

func (s *Service) OnAuthFailure(ctx context.Context, bot db.Bot, fence *ports.HostFence) error {
	if s.d.OnPhone != nil && s.d.OnPhone(bot.ID) {
		return nil
	}
	if bot.Model != nil && muse.IsMetaClaudeBot(bot.Kind, *bot.Model) {
		return nil
	}
	if bot.Kind == "agy" {
		if fence == nil {
			slog.Info("agy turn failed on authentication without an admitted host generation; not marking logged out", "bot", bot.Name)
			return nil
		}
		s.d.Agy.OnTurnAuthFailure(ctx, bot, *fence)
		return nil
	}
	if !loginline.HasLoginPrompt(bot.Kind) || fence == nil {
		return nil
	}
	host := fence.HostID
	identity, ok := s.turnIdentity(ctx, bot)
	if !ok {
		return nil
	}
	var known, changed bool
	ran, err := s.d.Hosts.RunIfCurrent(ctx, *fence, func(context.Context) error {
		known = s.d.Identities.IdentityKnown(host, identity)
		changed = known && s.d.Registry.Mark(host, identity, ViaTurn)
		return nil
	})
	if err != nil || !ran || !known {
		return err
	}
	if changed {
		slog.Info("a turn failed on authentication; asking the user to log this identity in again", "bot", bot.Name, "host", host, "identity", identity)
		s.d.Events.HostChanged(ctx, *fence)
		s.d.Push.SpawnAuthPush(ctx, host, bot.Kind, identity)
	}
	f := *fence
	s.d.Tasks.Go(s.d.Lifetime, "login prompt recheck", func(life context.Context) {
		s.d.Recheck.RecheckIdentityLogin(life, host, identity, f)
	})
	return nil
}

func (s *Service) OnTurnOK(ctx context.Context, bot db.Bot, fence *ports.HostFence) error {
	if s.d.OnPhone != nil && s.d.OnPhone(bot.ID) {
		return nil
	}
	if bot.Model != nil && muse.IsMetaClaudeBot(bot.Kind, *bot.Model) {
		return nil
	}
	if !loginline.HasLoginPrompt(bot.Kind) || fence == nil || s.d.Registry.Empty() {
		return nil
	}
	identity, ok := s.turnIdentity(ctx, bot)
	if !ok {
		return nil
	}
	host := fence.HostID
	changed := false
	if _, err := s.d.Hosts.RunIfCurrent(ctx, *fence, func(context.Context) error {
		changed = s.d.Registry.Clear(host, identity)
		return nil
	}); err != nil {
		return err
	}
	if changed {
		s.d.Events.HostChanged(ctx, *fence)
		s.d.Push.ClearAuthPush(host, bot.Kind, identity)
	}
	return nil
}

func (s *Service) ClearAndPush(ctx context.Context, host, identity string) {
	if !s.d.Registry.Clear(host, identity) {
		return
	}
	if fence, err := s.d.Hosts.Fence(ctx, host); err == nil && fence != nil {
		s.d.Events.HostChanged(ctx, *fence)
	}
	s.d.Push.ClearAuthPushAllKinds(host, identity)
}
