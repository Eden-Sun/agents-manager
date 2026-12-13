package claudeapi

import "github.com/Eden-Sun/agents-manager/godaemon/internal/config"

const (
	ProviderAnthropic = config.APIProviderAnthropic
	ProviderOpenAI    = config.APIProviderOpenAI
	ProviderGemini    = config.APIProviderGemini
)

var Efforts = config.ClaudeAPIEfforts

func ProviderOfModel(model string) string { return config.APIProviderOfModel(model) }
