package supwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type LazyPanes struct {
	Get  func() ports.RunPaneReader
	Mode ports.Mode
}

func (p LazyPanes) PortMode() ports.Mode { return p.Mode }

func (p LazyPanes) ReadRunPane(ctx context.Context, bot ports.BotID, runSession *ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (*string, error) {
	if p.Get != nil {
		if r := p.Get(); r != nil {
			return r.ReadRunPane(ctx, bot, runSession, paneID, source, lines)
		}
	}
	return nil, ports.NewPortError(ports.PortUnavailable, "run pane reader is not wired")
}

type LazyHostRuntime struct {
	Get  func() ports.HostRuntime
	Mode ports.Mode
}

func (h LazyHostRuntime) PortMode() ports.Mode { return h.Mode }

func (h LazyHostRuntime) resolve() (ports.HostRuntime, error) {
	if h.Get != nil {
		if r := h.Get(); r != nil {
			return r, nil
		}
	}
	return nil, ports.NewPortError(ports.PortUnavailable, "host runtime is not wired")
}

func (h LazyHostRuntime) CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	r, err := h.resolve()
	if err != nil {
		return nil, err
	}
	return r.CurrentFence(ctx, host)
}

func (h LazyHostRuntime) SessionForBot(ctx context.Context, bot ports.BotID, host ports.HostID) (*ports.SessionID, error) {
	r, err := h.resolve()
	if err != nil {
		return nil, err
	}
	return r.SessionForBot(ctx, bot, host)
}

func (h LazyHostRuntime) SessionForRun(ctx context.Context, run ports.RunID) (*ports.SessionID, error) {
	r, err := h.resolve()
	if err != nil {
		return nil, err
	}
	return r.SessionForRun(ctx, run)
}

func (h LazyHostRuntime) IsConnected(ctx context.Context, fence ports.HostFence, session ports.SessionID) (bool, error) {
	r, err := h.resolve()
	if err != nil {
		return false, err
	}
	return r.IsConnected(ctx, fence, session)
}
