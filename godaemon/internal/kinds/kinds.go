package kinds

const (
	ClaudeAPI = "claude-api"
	OpenAIAPI = "openai-api"
)

const APISQLList = "('claude-api','openai-api')"

func IsAPI(kind string) bool {
	return kind == ClaudeAPI || kind == OpenAIAPI
}
