package stuckturns

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pastedcontent"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

func jsonObject(line string) (map[string]any, bool) {
	var v any
	if err := json.Unmarshal([]byte(line), &v); err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

func str(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func ClaudeReplyAfter(log string, sent []string) *string {
	lines := strings.Split(strings.TrimSuffix(log, "\n"), "\n")
	start := -1
	for i := len(lines) - 1; i >= 0; i-- {
		t, ok := transcriptread.UserText(lines[i])
		if ok && slices.ContainsFunc(sent, func(s string) bool { return pastedcontent.IsSent(t, s) }) {
			start = i
			break
		}
	}
	if start < 0 {
		return nil
	}
	for _, line := range lines[start+1:] {
		if _, ok := transcriptread.UserText(line); ok {
			return nil
		}
		v, ok := jsonObject(line)
		if !ok {
			continue
		}
		if t, _ := str(v["type"]); t != "assistant" {
			continue
		}
		msg, ok := v["message"].(map[string]any)
		if !ok {
			return nil
		}
		if stop, _ := str(msg["stop_reason"]); stop != "end_turn" {
			continue
		}
		var texts []string
		if parts, ok := msg["content"].([]any); ok {
			for _, p := range parts {
				part, ok := p.(map[string]any)
				if !ok {
					continue
				}
				if pt, _ := str(part["type"]); pt != "text" {
					continue
				}
				if text, ok := str(part["text"]); ok {
					texts = append(texts, text)
				}
			}
		}
		if text := strings.Join(texts, "\n"); strings.TrimSpace(text) != "" {
			return &text
		}
	}
	return nil
}

func CodexReplyAfter(log string, sent []string) *string {
	lines := strings.Split(strings.TrimSuffix(log, "\n"), "\n")
	start := -1
	for i := len(lines) - 1; i >= 0; i-- {
		t, ok := codexrollout.CodexUserText(lines[i])
		if ok && slices.Contains(sent, t) {
			start = i
			break
		}
	}
	if start < 0 {
		return nil
	}
	for _, line := range lines[start+1:] {
		if _, ok := codexrollout.CodexUserText(line); ok {
			return nil
		}
		v, ok := jsonObject(line)
		if !ok {
			continue
		}
		p, _ := v["payload"].(map[string]any)
		if t, _ := str(v["type"]); t != "event_msg" {
			continue
		}
		if pt, _ := str(p["type"]); pt != "task_complete" {
			continue
		}
		last, ok := str(p["last_agent_message"])
		if !ok || strings.TrimSpace(last) == "" {
			return nil
		}
		return &last
	}
	return nil
}
