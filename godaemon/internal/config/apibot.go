package config

import (
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

const APIBotModel = "claude-opus-5-6"

const APIBotOpus55Model = "claude-opus-5-5"

const APIBotFableModel = "claude-fable-5-2"

func APIBotModelSupported(model string) bool {
	return model == APIBotModel || APIBotFastSupported(model)
}

func APIBotFastRefused(model string) bool {
	return APIBotModelSupported(model) && !APIBotFastSupported(model)
}

func APIBotFastSupported(model string) bool {
	return model == APIBotOpus55Model || model == APIBotFableModel
}

const (
	APIBotDefaultEffort       = "high"
	OpenAIAPIBotModel         = "gpt-6.2-astra"
	OpenAIAPIBotDefaultEffort = "medium"
	BotNameRule               = "1–32 個字，不可含 @ , : ;，空白只能單一個、夾在中間"
)

var (
	CLIKinds           = []string{"claude", "codex", "grok", "agy", "muse", kinds.MuseClaude}
	ProbedCLIKinds     = probedCLIKinds()
	APIBotKinds        = []string{kinds.ClaudeAPI, kinds.OpenAIAPI}
	OpenAIAPIBotModels = []string{"gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-luna"}
)

func probedCLIKinds() []string {
	out := make([]string, 0, len(CLIKinds))
	for _, k := range CLIKinds {
		if k != kinds.MuseClaude {
			out = append(out, k)
		}
	}
	return out
}

func OpenAIAPIEffortSupported(model, effort string) bool {
	list, _ := OpenAIAPIEffortsForModel(model)
	return slices.Contains(list, effort)
}

func APIBotModelSupportedFor(kind, model string) bool {
	switch kind {
	case kinds.ClaudeAPI:
		return APIBotModelSupported(model)
	case kinds.OpenAIAPI:
		return slices.Contains(OpenAIAPIBotModels, model)
	}
	return false
}

func APIBotDefaults(kind string) (model, effort string, ok bool) {
	switch kind {
	case kinds.ClaudeAPI:
		return APIBotModel, APIBotDefaultEffort, true
	case kinds.OpenAIAPI:
		return OpenAIAPIBotModel, OpenAIAPIBotDefaultEffort, true
	}
	return "", "", false
}

func ValidBotKind(kind string) bool {
	return slices.Contains(CLIKinds, kind) || kinds.IsAPI(kind)
}

func BotKindsList() string {
	return strings.Join(CLIKinds, ", ") + ", " + strings.Join(APIBotKinds, ", ")
}
