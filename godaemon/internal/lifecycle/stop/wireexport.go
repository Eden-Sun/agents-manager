package stop

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
)

func (s *Service) PaneGone(ctx context.Context, run db.Run) bool {
	pane := trimmed(run.PaneID)
	if run.PaneID == nil {
		return false
	}
	c, err := s.clientForRun(ctx, run)
	if err != nil {
		return false
	}
	info, err := c.paneGet(ctx, pane)
	if err != nil {
		return false
	}
	if info == nil {
		return true
	}
	return c.paneIDReused(ctx, run)
}

func (s *Service) Settler() *runstate.Settler { return s.settle }
