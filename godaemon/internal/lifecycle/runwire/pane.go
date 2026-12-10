package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type runRoute struct {
	host    string
	fence   ports.HostFence
	session ports.SessionID
}

func (b *Base) routeForRun(ctx context.Context, run db.Run) (runRoute, bool, error) {
	var host string
	var handedOff *string
	err := b.Store.Read(func(q db.CoreConn) error {
		var err error
		if handedOff, err = db.BotHandedOffTo(ctx, q, run.BotID); err != nil {
			return err
		}
		host, err = db.BotHost(ctx, q, run.BotID)
		return err
	})
	if err != nil {
		return runRoute{}, false, err
	}
	if handedOff != nil {
		return runRoute{}, false, nil
	}
	fence, err := b.fence(ctx, host)
	if err != nil {
		return runRoute{}, false, err
	}
	if fence == nil {
		return runRoute{}, false, nil
	}
	session, err := b.runSession(ctx, run)
	if err != nil {
		return runRoute{}, false, nil
	}
	connected, err := b.RT.HostRuntime.IsConnected(ctx, *fence, session)
	if err != nil || !connected {
		return runRoute{}, false, nil
	}
	return runRoute{host: host, fence: *fence, session: session}, true, nil
}

func (b *Base) readStyled(ctx context.Context, r runRoute, pane string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	out, err := b.RT.HerdrPort.PaneReadANSI(ctx, r.fence, r.session, pane, source, lines)
	if err == nil || !composer.AnsiUnsupported(err) {
		return out, err
	}
	return b.RT.HerdrPort.PaneRead(ctx, r.fence, r.session, pane, source, lines)
}
