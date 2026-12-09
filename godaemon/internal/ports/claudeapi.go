package ports

const (
	DefaultClaudeAPIKeyFile          = "~/.config/agents-manager/anthropic-api-key"
	DefaultClaudeAPIEndpoint         = "https://api.anthropic.com/v1/messages"
	DefaultClaudeAPITimeoutMS uint64 = 60000
)

type ClaudeAPIConfig struct {
	Enabled   bool
	KeyFile   string
	Endpoint  string
	TimeoutMS uint64
}
