package sendwire

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const relayWatchRows = 80

type relayScreens struct{ paneScreens }

func (s relayScreens) ReadStyled(ctx context.Context, pane string) (live.Snapshot, error) {
	h := s.c.herdr()
	r, err := h.PaneReadANSI(ctx, s.c.fence, s.c.session, pane, ports.PaneReadVisible, relayWatchRows)
	if err != nil && composer.AnsiUnsupported(err) {
		r, err = h.PaneRead(ctx, s.c.fence, s.c.session, pane, ports.PaneReadVisible, relayWatchRows)
	}
	if err != nil {
		return live.Snapshot{}, err
	}
	if r.PaneID != pane || r.Source != string(ports.PaneReadVisible) || r.Truncated {
		return live.Snapshot{}, errors.New("pane.read did not return the whole visible screen of pane " + pane)
	}
	return live.Snapshot{Text: r.Text, Format: r.Format}, nil
}

func (w *Wiring) RelayScreens(ctx context.Context, run db.Run) (live.Screens, string, bool) {
	if run.PaneID == nil {
		return nil, "", false
	}
	c, err := w.clientForRun(ctx, run)
	if err != nil {
		return nil, "", false
	}
	return relayScreens{paneScreens{c}}, *run.PaneID, true
}

func (w *Wiring) DismissRelayCompletion(ctx context.Context, screens live.Screens, pane, kind, screen, text string) (bool, error) {
	s, ok := screens.(relayScreens)
	if !ok {
		return false, upstream("relay screens were not built by this send wiring")
	}
	p, err := w.own(s.c)
	if err != nil {
		return false, err
	}
	return w.Delivery.DismissCodexCompletion(ctx, p, pane, kind, screen, text)
}
