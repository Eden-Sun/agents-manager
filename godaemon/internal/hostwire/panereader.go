package hostwire

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type PaneReader struct {
	Mode     ports.Mode
	Sessions *Sessions
	Herdr    ports.HerdrPort
}

var (
	_ ports.RunPaneReader       = PaneReader{}
	_ ports.StyledRunPaneReader = PaneReader{}
)

func (p PaneReader) PortMode() ports.Mode { return p.Mode }

func (s *Sessions) SessionRoutable(host, session string) bool {
	if host == hosts.LocalHost {
		return session == DefaultSession || session == s.LocalSession
	}
	entry, ok := s.Auth.Resolve(host)
	return ok && entry.Cfg.HerdrSession == session
}

func (p PaneReader) target(ctx context.Context, bot ports.BotID, runSession *ports.SessionID) (*ports.HostFence, ports.SessionID, error) {
	if err := p.Sessions.ready(); err != nil || p.Herdr == nil {
		return nil, "", failed(ErrNotWired)
	}
	var row *db.Bot
	var host string
	var handedOff bool
	if err := p.Sessions.Store.Read(func(q db.CoreConn) error {
		to, err := db.BotHandedOffTo(ctx, q, bot)
		if err != nil || to != nil {
			handedOff = to != nil
			return err
		}
		if host, err = db.BotHost(ctx, q, bot); err != nil {
			return err
		}
		if runSession == nil || *runSession == "" {
			row, err = db.Fetch[db.Bot](ctx, q, bot)
		}
		return err
	}); err != nil || handedOff {
		return nil, "", nil
	}
	var session string
	if runSession != nil && *runSession != "" {
		session = *runSession
	} else {
		if row == nil {
			return nil, "", nil
		}
		s, ok := p.Sessions.SessionForBot(*row, host)
		if !ok {
			return nil, "", nil
		}
		session = s
	}
	if !p.Sessions.SessionRoutable(host, session) {
		return nil, "", nil
	}
	fence, err := p.Sessions.Auth.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return nil, "", nil
	}
	return fence, session, nil
}

func (p PaneReader) ReadRunPane(ctx context.Context, bot ports.BotID, runSession *ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (*string, error) {
	fence, session, err := p.target(ctx, bot, runSession)
	if err != nil || fence == nil {
		return nil, err
	}
	read, err := p.Herdr.PaneRead(ctx, *fence, session, paneID, source, lines)
	if err != nil {
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	return &read.Text, nil
}

func (p PaneReader) ReadStyledRunPane(ctx context.Context, bot ports.BotID, runSession *ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (*string, error) {
	fence, session, err := p.target(ctx, bot, runSession)
	if err != nil || fence == nil {
		return nil, err
	}
	read, err := p.Herdr.PaneReadANSI(ctx, *fence, session, paneID, source, lines)
	if err == nil {
		if read.Format != "ansi" {
			slog.Debug("asked herdr for a styled read and got plain text; placeholders will read as busy", "pane", paneID, "format", read.Format)
		}
		return &read.Text, nil
	}
	if !composer.AnsiUnsupported(err) {
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	read, err = p.Herdr.PaneRead(ctx, *fence, session, paneID, source, lines)
	if err != nil {
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	return &read.Text, nil
}
