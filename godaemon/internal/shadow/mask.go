package shadow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const redactedMarker = "[REDACTED]"

type MaskTracker struct {
	MaskedDBColumns map[string]int
	MaskedJSONKeys  map[string]int
}

func NewMaskTracker() *MaskTracker {
	return &MaskTracker{
		MaskedDBColumns: make(map[string]int),
		MaskedJSONKeys:  make(map[string]int),
	}
}

func (m *MaskTracker) recordDBCol(table, col string) {
	if m == nil {
		return
	}
	m.MaskedDBColumns[table+"."+col]++
}

func (m *MaskTracker) recordJSONKey(key string) {
	if m == nil {
		return
	}
	m.MaskedJSONKeys[key]++
}

func (m *MaskTracker) sortedDBCols() []string {
	if m == nil {
		return nil
	}
	return sortedMapKeys(m.MaskedDBColumns)
}

func (m *MaskTracker) sortedJSONKeys() []string {
	if m == nil {
		return nil
	}
	return sortedMapKeys(m.MaskedJSONKeys)
}

func sortedMapKeys(m map[string]int) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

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

func isRFC3339Timestamp(s string) bool {
	if len(s) < 20 || len(s) > 35 {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return true
	}
	return false
}

func isULIDString(s string) bool {
	if len(s) != 26 {
		return false
	}
	if s[0] < '0' || s[0] > '7' {
		return false
	}
	hasAlpha := false
	hasDigit := false
	for i := 0; i < 26; i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
			continue
		}
		if (c >= 'A' && c <= 'H') || (c >= 'J' && c <= 'K') || (c >= 'M' && c <= 'N') || (c >= 'P' && c <= 'T') || (c >= 'V' && c <= 'Z') {
			hasAlpha = true
			continue
		}
		return false
	}
	return hasAlpha && hasDigit
}

func maskDBColumnValue(table, column, value string, redactContent bool, tracker *MaskTracker) string {
	if strings.HasSuffix(column, "_json") {
		var parsed any
		if err := json.Unmarshal([]byte(value), &parsed); err == nil {
			masked := maskJSONValueTracked(parsed, redactContent, tracker)
			if encoded, err := json.Marshal(masked); err == nil {
				return string(encoded)
			}
			return value
		}
		if redactContent {
			tracker.recordDBCol(table, column)
			if encoded, err := json.Marshal(contentDigest(value)); err == nil {
				return string(encoded)
			}
		}
		return value
	}
	if isDBSecretColumn(column) {
		tracker.recordDBCol(table, column)
		return secretDigest(value)
	}
	if redactContent && isContentKey(column) {
		tracker.recordDBCol(table, column)
		return contentDigest(value)
	}
	return value
}

func maskJSONValueTracked(v any, redactContent bool, tracker *MaskTracker) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSensitiveKey(k) {
				tracker.recordJSONKey(k)
				out[k] = redactedMarker
			} else if redactContent && isContentKey(k) {
				tracker.recordJSONKey(k)
				out[k] = digestAnyValue(val)
			} else {
				out[k] = maskJSONValueTracked(val, redactContent, tracker)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = maskJSONValueTracked(item, redactContent, tracker)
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
