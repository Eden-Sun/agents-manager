package hostwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Runtime struct {
	Mode     ports.Mode
	Sessions *Sessions
}

var (
	_ ports.HostRuntime      = Runtime{}
	_ ports.DaemonConnection = Connection{}
)

func (r Runtime) PortMode() ports.Mode { return r.Mode }

func failed(err error) error {
	return ports.NewPortErrorCause(ports.PortFailed, err.Error(), err)
}

func (r Runtime) CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if err := r.Sessions.ready(); err != nil {
		return nil, failed(err)
	}
	return r.Sessions.Auth.CurrentFence(ctx, host)
}

func (r Runtime) SessionForBot(ctx context.Context, bot ports.BotID, host ports.HostID) (*ports.SessionID, error) {
	if err := r.Sessions.ready(); err != nil {
		return nil, failed(err)
	}
	var row *db.Bot
	if err := r.Sessions.Store.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](ctx, q, bot)
		row = b
		return err
	}); err != nil {
		return nil, failed(err)
	}
	if row == nil {
		return nil, nil
	}
	session, ok := r.Sessions.SessionForBot(*row, host)
	if !ok {
		return nil, nil
	}
	return &session, nil
}

func (r Runtime) SessionForRun(ctx context.Context, run ports.RunID) (*ports.SessionID, error) {
	if err := r.Sessions.ready(); err != nil {
		return nil, failed(err)
	}
	var row *db.Run
	var host string
	if err := r.Sessions.Store.Read(func(q db.CoreConn) error {
		got, err := db.Fetch[db.Run](ctx, q, run)
		if err != nil || got == nil || (got.HerdrSession != nil && *got.HerdrSession != "") {
			row = got
			return err
		}
		row = got
		host, err = db.BotHost(ctx, q, got.BotID)
		return err
	}); err != nil {
		return nil, failed(err)
	}
	if row == nil {
		return nil, nil
	}
	if row.HerdrSession != nil && *row.HerdrSession != "" {
		session := *row.HerdrSession
		return &session, nil
	}
	session, ok := r.Sessions.SessionForHost(host)
	if !ok {
		return nil, nil
	}
	return &session, nil
}

func (r Runtime) IsConnected(ctx context.Context, fence ports.HostFence, session ports.SessionID) (bool, error) {
	if err := r.Sessions.ready(); err != nil {
		return false, failed(err)
	}
	if err := portConn(ctx, r.Sessions, fence); err != nil {
		return false, err
	}
	return r.Sessions.SessionConnected(fence.HostID, session), nil
}

func portConn(ctx context.Context, s *Sessions, fence ports.HostFence) error {
	current, err := s.Auth.IsCurrent(ctx, fence)
	if err != nil {
		return err
	}
	if current {
		return nil
	}
	now, err := s.Auth.CurrentFence(ctx, fence.HostID)
	if err != nil {
		return err
	}
	if now == nil {
		return ports.NewPortError(ports.PortNotFound, "host `"+fence.HostID+"`")
	}
	return ports.NewPortError(ports.PortConflict, "host `"+fence.HostID+"` was reconnected or reconfigured; the fence is stale")
}

type Connection struct {
	Mode     ports.Mode
	Sessions *Sessions
}

func (c Connection) PortMode() ports.Mode { return c.Mode }

func (c Connection) DaemonConnected() bool { return c.Sessions.LocalConnected() }
