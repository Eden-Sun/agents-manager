package hostwire

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
)

const DefaultSession = "default"

type ConnStatus interface {
	StatusOf(name string) (mgr.Status, bool)
}

type Sessions struct {
	Store            *db.CoreStore
	Auth             *hostauth.Manager
	Conns            ConnStatus
	LocalSession     string
	DefaultConnected *atomic.Bool
}

var ErrNotWired = errors.New("hostwire: dependency not wired")

func (s *Sessions) ready() error {
	if s == nil || s.Store == nil || s.Auth == nil || s.Conns == nil || s.DefaultConnected == nil {
		return ErrNotWired
	}
	return nil
}

func (s *Sessions) Ready() error { return s.ready() }

func (s *Sessions) LocalConnected() bool {
	if s == nil || s.Conns == nil {
		return false
	}
	st, ok := s.Conns.StatusOf(hosts.LocalHost)
	return ok && st.Connected
}

func (s *Sessions) SessionForHost(host string) (string, bool) {
	if host == hosts.LocalHost {
		return s.LocalSession, true
	}
	entry, ok := s.Auth.Resolve(host)
	if !ok {
		return "", false
	}
	return entry.Cfg.HerdrSession, true
}

func (s *Sessions) SessionForBot(bot db.Bot, host string) (string, bool) {
	if host == hosts.LocalHost {
		if bot.HerdrSession != nil {
			return *bot.HerdrSession, true
		}
		return s.LocalSession, true
	}
	return s.SessionForHost(host)
}

func (s *Sessions) SessionConnected(host, session string) bool {
	if host == hosts.LocalHost {
		if session == DefaultSession {
			return s.DefaultConnected.Load()
		}
		return session == s.LocalSession && s.LocalConnected()
	}
	entry, ok := s.Auth.Resolve(host)
	if !ok || entry.Cfg.HerdrSession != session {
		return false
	}
	st, ok := s.Conns.StatusOf(host)
	return ok && st.Connected
}

func (s *Sessions) botAndHost(ctx context.Context, botID string) (*db.Bot, string, error) {
	var bot *db.Bot
	var host string
	err := s.Store.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](ctx, q, botID)
		if err != nil || b == nil {
			return err
		}
		h, err := db.BotHost(ctx, q, botID)
		if err != nil {
			return err
		}
		bot, host = b, h
		return nil
	})
	return bot, host, err
}

func (s *Sessions) SessionForRun(ctx context.Context, run db.Run) (string, bool, error) {
	if run.HerdrSession != nil && *run.HerdrSession != "" {
		return *run.HerdrSession, true, nil
	}
	bot, host, err := s.botAndHost(ctx, run.BotID)
	if err != nil || bot == nil {
		return "", false, err
	}
	session, ok := s.SessionForBot(*bot, host)
	return session, ok, nil
}

func (s *Sessions) BotConnected(ctx context.Context, botID string) bool {
	if s.ready() != nil {
		return false
	}
	bot, host, err := s.botAndHost(ctx, botID)
	if err != nil || bot == nil {
		return false
	}
	session, ok := s.SessionForBot(*bot, host)
	return ok && s.SessionConnected(host, session)
}
