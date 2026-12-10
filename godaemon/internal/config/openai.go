package config

import (
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func OpenAIAPIEffortsForModel(model string) ([]string, bool) {
	switch strings.TrimSpace(model) {
	case "gpt-6-luna":
		return slices.Clone(EffortsForKind(kinds.OpenAIAPI)), true
	case "gpt-6.2-astra", "gpt-6.2-sol":
		return slices.Clone(EffortsForKind(kinds.ClaudeAPI)), true
	default:
		return nil, false
	}
}
