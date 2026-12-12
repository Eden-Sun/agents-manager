package claudeapi

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func openAIErrorCodes(raw []byte) (code, kind string) {
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return "", ""
	}
	m, _ := v.(map[string]any)
	e, _ := m["error"].(map[string]any)
	code, _ = e["code"].(string)
	kind, _ = e["type"].(string)
	return sanitizeOpenAICode(code), sanitizeOpenAICode(kind)
}

func sanitizeOpenAICode(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() == 64 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
