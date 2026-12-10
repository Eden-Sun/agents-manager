package runwire

import (
	"time"

	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type PollerState struct{ B *Base }

var _ poller.State = PollerState{}

func (s PollerState) InFlightTurn(ctx context.Context, run ports.RunID) (*db.Turn, error) {
	var out *db.Turn
	err := s.B.Store.Read(func(q db.CoreConn) error {
		var err error
		out, err = db.InFlightTurn(ctx, q, run)
		return err
	})
	return out, err
}

func (s PollerState) Run(ctx context.Context, run ports.RunID) (*db.Run, error) {
	return fetch[db.Run](ctx, s.B, run)
}

func (s PollerState) Bot(ctx context.Context, bot ports.BotID) (*db.Bot, error) {
	return fetch[db.Bot](ctx, s.B, bot)
}

func (s PollerState) EchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return s.B.TurnEchoTexts(ctx, turn)
}

func fetch[T db.Record](ctx context.Context, b *Base, id string) (*T, error) {
	var out *T
	err := b.Store.Read(func(q db.CoreConn) error {
		var err error
		out, err = db.Fetch[T](ctx, q, id)
		return err
	})
	return out, err
}

type PollerPane struct {
	B     *Base
	Route runRoute
}

var _ poller.Pane = PollerPane{}

func (p PollerPane) Read(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (poller.PaneRead, error) {
	r, err := p.B.RT.HerdrPort.PaneRead(ctx, p.Route.fence, p.Route.session, pane, source, lines)
	if err != nil {
		return poller.PaneRead{}, err
	}
	return poller.PaneRead{Text: r.Text}, nil
}

type PollerEffects struct{ B *Base }

var _ poller.Effects = PollerEffects{}

func (e PollerEffects) ClearTurnError(ctx context.Context, run ports.RunID, bot ports.BotID) error {
	if f := e.B.Peers.ClearTurnError; f != nil {
		return f(ctx, run, bot)
	}
	return ErrNotWired
}

func (e PollerEffects) ClientFor(ctx context.Context, run db.Run) (poller.Pane, error) {
	route, ok, err := e.B.routeForRun(ctx, run)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ports.NewPortError(ports.PortUnavailable, "run 所在主機未連線")
	}
	return PollerPane{B: e.B, Route: route}, nil
}

func (e PollerEffects) ObserveClaudeScreen(bot ports.BotID, text string) {
	if f := e.B.Peers.ObserveClaudeScreen; f != nil {
		f(bot, text)
	}
}

func (e PollerEffects) ObserveCompaction(ctx context.Context, run ports.RunID, text string) bool {
	return e.B.Peers.ObserveCompaction != nil && e.B.Peers.ObserveCompaction(ctx, run, text)
}

func (e PollerEffects) BotStatusChanged(ctx context.Context, bot ports.BotID) {
	_ = e.B.botStatus(ctx, bot)
}

func (e PollerEffects) CaptureUsageNotices(ctx context.Context, bot ports.BotID, run ports.RunID) error {
	if f := e.B.Peers.CaptureUsageNotices; f != nil {
		return f(ctx, bot, run)
	}
	return nil
}

func (e PollerEffects) Emit(ctx context.Context, kind string, payload map[string]any) error {
	return e.B.emit(ctx, kind, nil, payload)
}

type PollerFallback struct{ B *Base }

var _ poller.Fallback = PollerFallback{}

func (f PollerFallback) TryFallback(ctx context.Context, run ports.RunID, expected *ports.TurnID) (bool, error) {
	if fn := f.B.Peers.TryFallback; fn != nil {
		return fn(ctx, run, expected)
	}
	return false, ErrNotWired
}

type PollerObserved struct{ B *Base }

var _ poller.Observed = PollerObserved{}

func (o PollerObserved) inner() poller.Observed {
	if o.B.Peers.PollerObserved == nil {
		return nil
	}
	return o.B.Peers.PollerObserved()
}

func (o PollerObserved) Begin(ctx context.Context, run db.Run, turn ports.TurnID) any {
	if in := o.inner(); in != nil {
		return in.Begin(ctx, run, turn)
	}
	return nil
}

func (o PollerObserved) Observe(ctx context.Context, token any, turn ports.TurnID, kind, text string) error {
	if in := o.inner(); in != nil {
		return in.Observe(ctx, token, turn, kind, text)
	}
	return ErrNotWired
}

func (o PollerObserved) Finish(ctx context.Context, run ports.RunID, turn ports.TurnID) (bool, error) {
	if in := o.inner(); in != nil {
		return in.Finish(ctx, run, turn)
	}
	return false, ErrNotWired
}

func (b *Base) PollerDeps(pollers *poller.ProgressPollers, emitted *poller.ProgressEmitted, interval func(ports.RunID) time.Duration) poller.Deps {
	return poller.Deps{
		Clock:    b.RT.Clock,
		Locks:    b.RT.BotLock,
		Tasks:    b.RT.BgTasks,
		State:    PollerState{B: b},
		Screen:   poller.Screens{Parser: b.RT.CaptureParser},
		Observed: PollerObserved{B: b},
		Fallback: PollerFallback{B: b},
		Effects:  PollerEffects{B: b},
		Pollers:  pollers,
		Emitted:  emitted,
		Interval: interval,
	}
}
