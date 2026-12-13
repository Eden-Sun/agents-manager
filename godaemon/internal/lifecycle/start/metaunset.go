package start

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func claudeEnvUnsetLine(bot db.Bot) string {
	if bot.Kind != kinds.MuseClaude {
		return ""
	}
	return "unset " + strings.Join(muse.AnthropicBadEnvKeys, " ") + "\n"
}
