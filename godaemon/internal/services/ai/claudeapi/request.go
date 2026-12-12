package claudeapi

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Request struct {
	Endpoint  string
	Key       string
	Model     string
	Effort    string
	MaxTokens uint32
	Timeout   time.Duration
	System    *string
	Format    any
	Prompt    string
	Stream    bool
}

func (r Request) String() string {
	return "claudeapi.Request(endpoint: " + r.Endpoint + ", key: <redacted>, model: " + r.Model + ")"
}

func (r Request) Body() ([]byte, error) {
	body := map[string]any{
		"model":      r.Model,
		"max_tokens": r.MaxTokens,
		"messages":   []any{map[string]any{"role": "user", "content": r.Prompt}},
	}
	if r.Stream {
		body["stream"] = true
	}
	if r.System != nil {
		body["system"] = *r.System
	}
	output := map[string]any{}
	if r.Effort != "" {
		output["effort"] = r.Effort
	}
	if r.Format != nil {
		output["format"] = map[string]any{"type": "json_schema", "schema": r.Format}
	}
	if len(output) > 0 {
		body["output_config"] = output
	}
	return serdejson.MarshalSorted(body)
}
