package screen

import "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"

func AutoModeBlockedChoices(line string) (once, always bool) {
	return tuiprompts.AutoModeBlockedChoices(line)
}
