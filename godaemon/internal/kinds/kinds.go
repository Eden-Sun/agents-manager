package kinds

const (
	ClaudeAPI  = "claude-api"
	OpenAIAPI  = "openai-api"
	MuseClaude = "muse-claude"
)

func Harness(kind string) string {
	if kind == MuseClaude {
		return "claude"
	}
	return kind
}

const APISQLList = "('claude-api','openai-api')"

func IsAPI(kind string) bool {
	return kind == ClaudeAPI || kind == OpenAIAPI
}
