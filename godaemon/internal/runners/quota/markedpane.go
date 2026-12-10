package quota

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/probews"
)

const (
	markedPaneTick   = 700 * time.Millisecond
	markedPaneRetype = 5 * time.Second
	markedPaneSends  = 3
	markedPaneLines  = 400
	markedPaneSource = "recent_unwrapped"
	sendLineSettle   = 200 * time.Millisecond
)

type ProbePane interface {
	Socket() string
	WorkspaceCreate(ctx context.Context, cwd, label string, env map[string]string) (workspaceID, paneID string, err error)
	WorkspaceList(ctx context.Context) ([]string, error)
	WorkspaceClose(ctx context.Context, workspaceID string) error
	PaneSendText(ctx context.Context, paneID, text string) error
	PaneSendKeys(ctx context.Context, paneID string, keys []string) error
	PaneRead(ctx context.Context, paneID, source string, lines uint32) (string, error)
}

type MarkedKind int

const (
	MarkedDone MarkedKind = iota
	MarkedEarly
	MarkedTimedOut
)

type MarkedRun[T any] struct {
	Kind   MarkedKind
	Value  T
	Screen string
}

type MarkedPane struct {
	Clock ports.Clock
	Probe *probews.Registry
}

func (m MarkedPane) sendLine(ctx context.Context, c ProbePane, pane, line string) error {
	if err := c.PaneSendText(ctx, pane, line); err != nil {
		return err
	}
	if err := m.Clock.Sleep(ctx, sendLineSettle); err != nil {
		return err
	}
	return c.PaneSendKeys(ctx, pane, []string{"Enter"})
}

func (m MarkedPane) SweepLeftovers(ctx context.Context, c ProbePane, what string) {
	ours := m.Probe.Leftovers(c.Socket())
	if len(ours) == 0 {
		return
	}
	list, err := c.WorkspaceList(ctx)
	if err != nil {
		slog.Debug("claude probe: could not list workspaces to sweep leftovers", "error", err)
		return
	}
	for _, id := range ours {
		if !slices.Contains(list, id) {
			m.Probe.Closed(ctx, c.Socket(), id)
			continue
		}
		if err := c.WorkspaceClose(ctx, id); err != nil {
			slog.Warn("claude probe left behind not closed", "workspace", id, "what", what, "error", err)
			continue
		}
		m.Probe.Closed(ctx, c.Socket(), id)
		slog.Info("closed a claude quota probe left behind", "workspace", id, "what", what)
	}
}

func (m MarkedPane) closeWorkspace(ctx context.Context, c ProbePane, ws string) {
	if err := c.WorkspaceClose(ctx, ws); err != nil {
		slog.Warn("claude quota probe workspace not closed", "workspace", ws, "error", err)
		return
	}
	m.Probe.Closed(ctx, c.Socket(), ws)
}

func RunMarkedPane[T any](ctx context.Context, m MarkedPane, c ProbePane, cwd, label string, env map[string]string, cmd string,
	timeout time.Duration, begin string, done func(string) (T, bool), early func(string) bool) (out MarkedRun[T], err error) {
	m.SweepLeftovers(ctx, c, "leftover")
	ws, pane, err := c.WorkspaceCreate(ctx, cwd, label, env)
	if err != nil {
		return out, err
	}
	release := m.Probe.Register(ctx, c.Socket(), ws)
	closed := false
	finish := func() {
		closed = true
		m.closeWorkspace(ctx, c, ws)
		release()
	}
	defer func() {
		if !closed {
			m.closeWorkspace(context.WithoutCancel(ctx), c, ws)
			release()
		}
	}()

	if err := m.Clock.Sleep(ctx, markedPaneTick); err != nil {
		return out, err
	}
	sends := 1
	sentAt := m.Clock.MonoNow()
	if err := m.sendLine(ctx, c, pane, cmd); err != nil {
		return out, err
	}
	start := m.Clock.MonoNow()
	last := ""
	for m.Clock.Since(start) < timeout {
		if err := m.Clock.Sleep(ctx, markedPaneTick); err != nil {
			return out, err
		}
		last, err = c.PaneRead(ctx, pane, markedPaneSource, markedPaneLines)
		if err != nil {
			return out, err
		}
		if found, ok := done(last); ok {
			finish()
			return MarkedRun[T]{Kind: MarkedDone, Value: found}, nil
		}
		if early(last) {
			finish()
			return MarkedRun[T]{Kind: MarkedEarly, Screen: last}, nil
		}
		if sends < markedPaneSends && !strings.Contains(last, begin) && m.Clock.Since(sentAt) > markedPaneRetype {
			slog.Debug("quota probe pane swallowed the command; retyping", "label", label, "sends", sends)
			_ = m.sendLine(ctx, c, pane, cmd)
			sends++
			sentAt = m.Clock.MonoNow()
		}
	}
	finish()
	return MarkedRun[T]{Kind: MarkedTimedOut, Screen: last}, nil
}
