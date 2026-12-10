package agy

import (
	"encoding/json"
	"io"
	"os"
	"strings"
)

func ReadTail(path string, max int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	start := st.Size() - max
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	buf, err := io.ReadAll(io.LimitReader(f, max))
	if err != nil {
		return "", err
	}
	return string(buf), nil
}

func UserRequest(content string) (string, bool) {
	const open, close = "<USER_REQUEST>", "</USER_REQUEST>"
	s := strings.Index(content, open)
	if s < 0 {
		return "", false
	}
	start := s + len(open)
	e := strings.Index(content[start:], close)
	if e < 0 {
		return "", false
	}
	return strings.TrimSpace(content[start : start+e]), true
}

func parseObject(line string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil || v == nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return v, true
}

func splitLines(s string) []string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func UserText(line string) (string, bool) {
	v, ok := parseObject(line)
	if !ok {
		return "", false
	}
	if t, _ := v["type"].(string); t != "USER_INPUT" {
		return "", false
	}
	content, ok := v["content"].(string)
	if !ok {
		return "", false
	}
	return UserRequest(content)
}

func AssistantText(line string) (string, bool) {
	v, ok := parseObject(line)
	if !ok {
		return "", false
	}
	ty, ok := v["type"].(string)
	if !ok {
		return "", false
	}
	ty = strings.ToUpper(ty)
	if !(strings.Contains(ty, "PLANNER_RESPONSE") || strings.Contains(ty, "NOTIFY_USER")) {
		return "", false
	}
	var text string
	switch c := v["content"].(type) {
	case string:
		text = c
	case map[string]any:
		found := false
		for _, k := range []string{"response", "text", "message", "content", "notification"} {
			if s, ok := c[k].(string); ok {
				text = s
				found = true
				break
			}
		}
		if !found {
			return "", false
		}
	default:
		return "", false
	}
	text = strings.TrimSpace(text)
	return text, text != ""
}

type Exchange struct {
	User      string
	HasUser   bool
	Assistant string
	HasAssist bool
}

func LastExchange(jsonl string) Exchange {
	var out Exchange
	for _, line := range splitLines(jsonl) {
		if u, ok := UserText(line); ok {
			out = Exchange{User: u, HasUser: true}
		} else if a, ok := AssistantText(line); ok {
			out.Assistant = a
			out.HasAssist = true
		}
	}
	return out
}

func LastInputTokens(jsonl string) (int64, bool) {
	lines := splitLines(jsonl)
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		v, ok := parseObject(line)
		if !ok {
			continue
		}
		if _, ok := AssistantText(line); !ok {
			continue
		}
		input := int64At(v, "input_tokens")
		cached := int64At(v, "cache_read_tokens")
		if n := input + cached; n > 0 {
			return n, true
		}
		return 0, false
	}
	return 0, false
}

func int64At(v map[string]any, key string) int64 {
	n, ok := v[key].(json.Number)
	if !ok {
		return 0
	}
	i, err := n.Int64()
	if err != nil {
		return 0
	}
	return i
}

func AttributionStep(model string) map[string]any {
	m := strings.TrimSpace(model)
	trailer := "Co-Authored-By: Gemini <noreply@google.com>"
	if m != "" && !strings.EqualFold(m, "auto") {
		trailer = "Co-Authored-By: Gemini (" + m + ") <noreply@google.com>"
	}
	msg := "執行 `git commit` 時，**必須**在 commit message 尾端加上獨立一行：`" + trailer + "`（前面空一行；已經有 `Co-Authored-By:` 就不重複加）。"
	return map[string]any{"systemMessage": map[string]any{"systemMessage": msg}}
}

func LastRecordAt(jsonl string) (string, bool) {
	lines := strings.Split(jsonl, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		v, ok := parseObject(strings.TrimSuffix(lines[i], "\r"))
		if !ok {
			continue
		}
		if s, ok := v["created_at"].(string); ok {
			return s, true
		}
	}
	return "", false
}

func LastAssistantAt(jsonl string) (string, bool) {
	lines := strings.Split(jsonl, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSuffix(lines[i], "\r")
		v, ok := parseObject(line)
		if !ok {
			continue
		}
		if _, ok := AssistantText(line); !ok {
			continue
		}
		if at, ok := v["created_at"].(string); ok {
			return at, true
		}
	}
	return "", false
}
