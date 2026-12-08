package shadow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const redactedMarker = "[REDACTED]"

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func contentDigest(s string) string {
	if isAlreadyContentDigest(s) {
		return s
	}
	return fmt.Sprintf("<redacted:len=%d:sha256=%s>", len(s), sha256Hex([]byte(s))[:16])
}

func secretDigest(s string) string {
	if isAlreadySecretDigest(s) {
		return s
	}
	return fmt.Sprintf("<sha256:%s>", sha256Hex([]byte(s)))
}

func isAlreadyContentDigest(s string) bool {
	return strings.HasPrefix(s, "<redacted:len=") && strings.HasSuffix(s, ">")
}

func isAlreadySecretDigest(s string) bool {
	return strings.HasPrefix(s, "<sha256:") && strings.HasSuffix(s, ">") && len(s) == len("<sha256:>")+64
}

func isDBSecretColumn(column string) bool {
	lower := strings.ToLower(column)
	switch lower {
	case "token", "password", "secret", "cookie", "api_key":
		return true
	}
	for _, suf := range []string{"_token", "token_hash", "_secret", "_password", "_cookie", "_api_key"} {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(key)
	switch lower {
	case "authorization", "cookie", "set-cookie", "token", "secret", "password", "key", "api_key", "api-key":
		return true
	}
	for _, suf := range []string{"_token", "-token", "_secret", "-secret", "_password", "-password", "_key", "-key", "_cookie", "token_hash"} {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

func isContentKey(key string) bool {
	switch strings.ToLower(key) {
	case "content",
		"prompt",
		"prompt_text",
		"text",
		"body",
		"message",
		"summary",
		"transcript",
		"reply",
		"last_message",
		"last_assistant_message",
		"last-assistant-message",
		"tool_input",
		"tool_response",
		"input-messages",
		"input_messages",
		"final_text",
		"outcome_summary":
		return true
	default:
		return false
	}
}

func maskDBColumnValue(column, value string, redactContent bool) string {
	if strings.HasSuffix(column, "_json") {
		var parsed any
		if err := json.Unmarshal([]byte(value), &parsed); err == nil {
			masked := maskJSONValue(parsed, redactContent)
			if encoded, err := json.Marshal(masked); err == nil {
				return string(encoded)
			}
			return value
		}
		if redactContent {
			if encoded, err := json.Marshal(contentDigest(value)); err == nil {
				return string(encoded)
			}
		}
		return value
	}
	if isDBSecretColumn(column) {
		return secretDigest(value)
	}
	if redactContent && isContentKey(column) {
		return contentDigest(value)
	}
	return value
}

func maskJSONValue(v any, redactContent bool) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSensitiveKey(k) {
				out[k] = redactedMarker
			} else if redactContent && isContentKey(k) {
				out[k] = digestAnyValue(val)
			} else {
				out[k] = maskJSONValue(val, redactContent)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = maskJSONValue(item, redactContent)
		}
		return out
	default:
		return v
	}
}

func digestAnyValue(v any) any {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		return contentDigest(s)
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return contentDigest(fmt.Sprint(v))
	}
	return contentDigest(string(encoded))
}
