package hookrecv

import "github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"

type HookBody struct {
	BotID      string  `json:"bot_id"`
	Provider   string  `json:"provider" serde:"default"`
	Payload    any     `json:"payload" serde:"default"`
	ReceivedAt *string `json:"received_at"`
	Truncated  bool    `json:"truncated" serde:"default"`
	RunID      *string `json:"run_id,omitempty"`
}

func DecodeHookBody(line string) (HookBody, error) {
	var b HookBody
	err := serdejson.UnmarshalString(line, &b)
	return b, err
}
