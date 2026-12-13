package start

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func claudeEnvUnsetLine(bot db.Bot) string {
	if bot.Kind != "claude" {
		return ""
	}
	if muse.IsMetaAPIBot(bot.Kind, bot.Model) {
		return "unset " + strings.Join(muse.AnthropicBadEnvKeys, " ") + "\n"
	}
	keys := append(append([]string{}, muse.MetaClaudeEnvKeys...), muse.AnthropicBadEnvKeys...)
	return "if [ \"${ANTHROPIC_BASE_URL:-}\" = \"" + muse.MetaAPIBaseURL + "\" ]; then unset " + strings.Join(keys, " ") + "; fi\n"
}
