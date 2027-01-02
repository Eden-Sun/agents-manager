package live

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
)

func screenShowsPendingSettings(bot db.Bot, run db.Run, seen CodexRuntime) bool {
	base := run.LaunchRev
	if run.LiveRev != nil {
		base = run.LiveRev
	}
	if base == nil || !launchrev.IsStale(bot, run) {
		return false
	}
	want := Settings{Fast: bot.Fast != 0}
	if bot.Model != nil {
		want.Model = strings.TrimSpace(*bot.Model)
	}
	if bot.Effort != nil {
		want.Effort = *bot.Effort
	}
	if Verify(seen, want, []string{"fast"}) != nil {
		return false
	}
	efforts := []*string{bot.Effort, run.RuntimeEffort, nil}
	for _, e := range config.EffortsForKind("codex") {
		efforts = append(efforts, &e)
	}
	for _, model := range []*string{bot.Model, run.RuntimeModel, run.LaunchModel, nil} {
		if !sameOptString(model, bot.Model) && want.Model == "" {
			continue
		}
		for _, effort := range efforts {
			if ConfiguredEffort(want) == "" && !(sameOptString(model, bot.Model) && sameOptString(effort, bot.Effort)) {
				continue
			}
			for _, fast := range []int64{0, 1} {
				prior := bot
				prior.Model, prior.Effort, prior.Fast = model, effort, fast
				if launchrev.Of(prior) == *base {
					return true
				}
			}
		}
	}
	return false
}
