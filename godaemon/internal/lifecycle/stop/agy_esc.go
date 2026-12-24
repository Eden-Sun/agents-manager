package stop

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	agyEscPresses = 3
	agyEscReads   = 4
	agyEscPause   = 400 * time.Millisecond
)

func (s *Service) agyEscLanded(ctx context.Context, c client, target string, run db.Run) (bool, int) {
	pane := trimmed(run.PaneID)
	presses := 1
	if pane == "" {
		return false, presses
	}
	for {
		last := agyscreen.EscUnreadable
		for range agyEscReads {
			_ = s.d.Clock.Sleep(ctx, agyEscPause)
			read, err := c.readStyled(ctx, pane)
			if err != nil || read.PaneID != pane {
				last = agyscreen.EscUnreadable
				continue
			}
			last = agyscreen.AfterEsc(composer.StripANSI(read.Text))
			if last == agyscreen.EscInterrupted || last == agyscreen.EscIdle {
				return true, presses
			}
		}
		if last != agyscreen.EscStillRunning || presses == agyEscPresses {
			return false, presses
		}
		if err := c.sendKeys(ctx, target, "esc"); err != nil {
			return false, presses
		}
		presses++
	}
}
