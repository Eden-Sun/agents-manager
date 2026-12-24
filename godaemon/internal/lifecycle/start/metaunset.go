package start

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func childIdentityUnsetLine(bot db.Bot) string {
	if bot.ManagedBy == "child" {
		return ""
	}
	return "unset AM_CHILD_OF\n"
}

func claudeEnvUnsetLine(bot db.Bot, env map[string]any) string {
	if bot.Kind != kinds.MuseClaude {
		return ""
	}
	keys := make([]string, 0, len(muse.AnthropicBadEnvKeys))
	for _, k := range muse.AnthropicBadEnvKeys {
		if _, ours := env[k]; ours {
			continue
		}
		keys = append(keys, k)
	}
	return "unset " + strings.Join(keys, " ") + "\n"
}
