package claudeapi

import (
	"encoding/json"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Usage struct {
	InputTokens              *int64
	OutputTokens             *int64
	CacheCreationInputTokens *int64
	CacheReadInputTokens     *int64
	AudioSeconds             *float64
}

func ParseUsage(usage any) *Usage {
	m, ok := usage.(map[string]any)
	if !ok {
		return nil
	}
	return &Usage{
		InputTokens:              int64Field(m, "input_tokens"),
		OutputTokens:             int64Field(m, "output_tokens"),
		CacheCreationInputTokens: int64Field(m, "cache_creation_input_tokens"),
		CacheReadInputTokens:     int64Field(m, "cache_read_input_tokens"),
	}
}

func decodeReply(raw []byte) map[string]any {
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return nil
	}
	m, _ := v.(map[string]any)
	return m
}

func int64Field(m map[string]any, key string) *int64 {
	n, ok := m[key].(json.Number)
	if !ok {
		return nil
	}
	v, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil {
		return nil
	}
	return &v
}

func messageText(content []any) string {
	for _, block := range content {
		switch b := block.(type) {
		case map[string]any:
			if text, ok := b["text"].(string); ok {
				return text
			}
		case string:
			return b
		}
	}
	return ""
}

type Reply struct {
	Text       string
	Model      string
	StopReason string
	Usage      *Usage
}
