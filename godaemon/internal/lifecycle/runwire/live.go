package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const relayScreenLines = 80

type LiveEmitter struct{ B *Base }

var _ live.Emitter = LiveEmitter{}

func (e LiveEmitter) BotChanged(ctx context.Context, botID string) {
	e.B.emitWarn(ctx, "bot_changed", &botID, map[string]any{"bot_id": botID})
}

func (e LiveEmitter) BotStatus(ctx context.Context, botID string) {
	_ = e.B.botStatus(ctx, botID)
}

type RelayScreens struct {
	B     *Base
	Route runRoute
}

var _ live.Screens = RelayScreens{}

func (s RelayScreens) Read(ctx context.Context, pane string) (string, error) {
	r, err := s.B.RT.HerdrPort.PaneRead(ctx, s.Route.fence, s.Route.session, pane, ports.PaneReadVisible, relayScreenLines)
	if err != nil {
		return "", err
	}
	if err := sameRead(r, pane); err != nil {
		return "", err
	}
	return r.Text, nil
}

func (s RelayScreens) ReadStyled(ctx context.Context, pane string) (live.Snapshot, error) {
	r, err := s.B.readStyled(ctx, s.Route, pane, ports.PaneReadVisible, relayScreenLines)
	if err != nil {
		return live.Snapshot{}, err
	}
	if err := sameRead(r, pane); err != nil {
		return live.Snapshot{}, err
	}
	format := r.Format
	if format == "" {
		format = "plain"
	}
	return live.Snapshot{Text: r.Text, Format: format}, nil
}

func (s RelayScreens) SendText(ctx context.Context, pane, text string) error {
	return s.B.RT.HerdrPort.PaneSendText(ctx, s.Route.fence, s.Route.session, pane, text)
}

func (s RelayScreens) SendKey(ctx context.Context, pane, key string) error {
	return s.B.RT.HerdrPort.PaneSendKeys(ctx, s.Route.fence, s.Route.session, pane, []string{key})
}

func sameRead(r ports.HerdrPaneRead, pane string) error {
	if r.PaneID != "" && r.PaneID != pane {
		return ports.NewPortError(ports.PortUnavailable, "pane.read 回的是別的 pane")
	}
	if r.Source != "" && r.Source != string(ports.PaneReadVisible) {
		return ports.NewPortError(ports.PortUnavailable, "pane.read 回的來源不是 visible")
	}
	return nil
}

type LiveRelayHooks struct{ B *Base }

var _ live.RelayHooks = LiveRelayHooks{}

func (h LiveRelayHooks) LockBot(ctx context.Context, botID string) func() {
	guard, err := h.B.RT.BotLock.LockBot(ctx, botID)
	if err != nil {
		return func() {}
	}
	return guard.Unlock
}

func (h LiveRelayHooks) EmitMessageAdded(ctx context.Context, botID string, m db.Message) {
	if svc, err := use(h.B.Peers.Messages); err == nil {
		svc.EmitMessageAdded(ctx, botID, m)
	}
}

func (h LiveRelayHooks) TurnChanged(ctx context.Context, turnID string) {
	_ = h.B.RT.TurnEvents.TurnChanged(context.WithoutCancel(ctx), turnID)
}

func (h LiveRelayHooks) ArmProgress(ctx context.Context, runID, botID, turnID string) {
	if p, err := use(h.B.Peers.Poller); err == nil {
		p.ArmProgress(ctx, runID, botID, turnID)
	}
}

func (h LiveRelayHooks) MarkRunExited(ctx context.Context, runID, reason string) {
	h.B.markRunExited(ctx, runID, reason)
}

func (h LiveRelayHooks) SweepDeadPanes(ctx context.Context) {
	if f := h.B.Peers.SweepDeadPanes; f != nil {
		f(ctx)
	}
}

func (h LiveRelayHooks) PaneGone(ctx context.Context, run db.Run) bool {
	st, err := use(h.B.Peers.Stop)
	return err == nil && st.PaneGone(ctx, run)
}

func (h LiveRelayHooks) ScreensFor(ctx context.Context, run db.Run) (live.Screens, string, bool) {
	if run.PaneID == nil || *run.PaneID == "" {
		return nil, "", false
	}
	route, ok, err := h.B.routeForRun(ctx, run)
	if err != nil || !ok {
		return nil, "", false
	}
	return RelayScreens{B: h.B, Route: route}, *run.PaneID, true
}

func (h LiveRelayHooks) DismissCompletion(ctx context.Context, pane, kind, screen, text string) (bool, error) {
	if f := h.B.Peers.DismissCompletion; f != nil {
		return f(ctx, pane, kind, screen, text)
	}
	return false, ErrNotWired
}

func (h LiveRelayHooks) SessionForHost(_ context.Context, host string) (string, bool) {
	return h.B.SessionForHost(host)
}

func (h LiveRelayHooks) IsSlashCommand(text string) bool { return transcript.IsSlashCommand(text) }

func (b *Base) markRunExited(ctx context.Context, runID, reason string) {
	if f := b.Peers.MarkRunExited; f != nil {
		f(ctx, runID, reason)
		return
	}
	if q, err := use(b.Peers.Queue); err == nil {
		q.MarkRunExited(ctx, runID, reason)
	}
}
