package claudeapi

import (
	"slices"
	"strings"
)

const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
)

var (
	Efforts            = []string{"low", "medium", "high", "xhigh", "max"}
	OpenAIUseModels    = []string{"gpt-6-luna"}
	OpenAIAPIBotModels = []string{"gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-luna"}
)

func ProviderOfModel(model string) string {
	m := strings.TrimSpace(model)
	if slices.Contains(OpenAIUseModels, m) || slices.Contains(OpenAIAPIBotModels, m) {
		return ProviderOpenAI
	}
	return ProviderAnthropic
}

func GroupAllowsOpenAI(group string) bool { return group == "translate" }

func UseAllowsOpenAI(use string) bool { return use == "message_translate" }
