package tuiprompts

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func ShowsLoginProblem(ctx context.Context, reader ports.RunPaneReader, bot ports.BotID, runSession *ports.SessionID, paneID string) (shows, known bool) {
	pane := strings.TrimSpace(paneID)
	if pane == "" {
		return false, false
	}
	screen, err := reader.ReadRunPane(ctx, bot, runSession, pane, ports.PaneReadVisible, 80)
	if err != nil || screen == nil {
		return false, false
	}
	return LoginProblemOnScreen(*screen), true
}
