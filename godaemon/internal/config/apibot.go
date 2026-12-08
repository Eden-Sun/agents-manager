package config

const APIBotModel = "claude-opus-5-5"

const APIBotFableModel = "claude-fable-5-2"

func APIBotModelSupported(model string) bool {
	return model == APIBotModel || model == APIBotFableModel
}
