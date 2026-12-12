package hostshell

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shellstream"
)

type SessionClients interface {
	SessionClient(host ports.HostID, session ports.SessionID) (*herdr.Client, bool)
}

type StreamSource struct {
	shells  *Service
	clients SessionClients
}

var _ shellstream.Source = (*StreamSource)(nil)

func NewStreamSource(shells *Service, clients SessionClients) (*StreamSource, error) {
	if shells == nil || clients == nil {
		return nil, ErrNotReady
	}
	return &StreamSource{shells: shells, clients: clients}, nil
}

func (s *StreamSource) ObserveCmd(ctx context.Context, host, paneID string, cols, rows uint32) (herdr.ObserveCmd, error) {
	_, _, session, err := s.shells.pinned(ctx, host, paneID, View)
	if err != nil {
		return herdr.ObserveCmd{}, err
	}
	c, ok := s.clients.SessionClient(host, session)
	if !ok || c == nil {
		return herdr.ObserveCmd{}, &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("Herdr session `%s` for host `%s` is not configured", session, host)}
	}
	return c.ObserveCmd(paneID, cols, rows), nil
}

func (s *StreamSource) ReadQuick(ctx context.Context, host, paneID string, lines uint32) (string, error) {
	_, read, err := s.shells.readQuick(ctx, host, paneID, lines)
	return read.Text, err
}

func (s *StreamSource) GeometryChecked(ctx context.Context, host, paneID string) (cols, rows *uint32, err error) {
	return s.shells.geometryChecked(ctx, host, paneID)
}

func (s *Service) readQuick(ctx context.Context, host, paneID string, lines uint32) (string, ports.HerdrPaneRead, error) {
	shell, fence, session, err := s.pinned(ctx, host, paneID, View)
	if err != nil {
		return "", ports.HerdrPaneRead{}, err
	}
	read, err := s.deps.Herdr.PaneReadANSI(ctx, fence, session, paneID, ports.PaneReadVisible, lines)
	if err != nil {
		return "", ports.HerdrPaneRead{}, up(err)
	}
	return shell.CWD, read, nil
}

func (s *Service) geometryChecked(ctx context.Context, host, paneID string) (cols, rows *uint32, err error) {
	shell, fence, session, err := s.pinned(ctx, host, paneID, View)
	if err != nil {
		return nil, nil, err
	}
	current, err := s.deps.Herdr.PaneGet(ctx, fence, session, paneID)
	if err != nil {
		return nil, nil, up(err)
	}
	if current == nil || !samePane(shell, current) {
		return nil, nil, notFound("shell")
	}
	size, ok, err := s.deps.Herdr.PaneSize(ctx, fence, session, paneID)
	if err != nil || !ok {
		return nil, nil, nil
	}
	return &size.Cols, &size.Rows, nil
}
