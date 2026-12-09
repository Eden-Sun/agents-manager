package transcript

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const (
	MaxReadBytes   int64 = 8 * 1024 * 1024
	HistoryMark          = "---AM-GROK-HISTORY---"
	userQueryOpen        = "<user_query>"
	userQueryClose       = "</user_query>"
)

type ActiveSession struct {
	SessionID string
	PID       int64
	CWD       string
}

func ValidSessionID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func ParseActive(text string) []ActiveSession {
	v, err := serdejson.DecodeAny(strings.TrimSpace(text))
	if err != nil {
		return nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]ActiveSession, 0, len(arr))
	for _, el := range arr {
		m, ok := el.(map[string]any)
		if !ok {
			return nil
		}
		sid, ok := m["session_id"].(string)
		if !ok {
			return nil
		}
		s := ActiveSession{SessionID: sid}
		if raw, present := m["pid"]; present {
			if s.PID, ok = asI64(raw); !ok {
				return nil
			}
		}
		if raw, present := m["cwd"]; present {
			if s.CWD, ok = raw.(string); !ok {
				return nil
			}
		}
		if ValidSessionID(s.SessionID) {
			out = append(out, s)
		}
	}
	return out
}

func trimSlashes(p string) string { return strings.TrimRight(p, "/") }

func PickSession(active []ActiveSession, panePIDs []int32, cwd *string, taken map[string]bool) (string, bool) {
	if len(panePIDs) > 0 {
		var hits []string
		for _, s := range active {
			if taken[s.SessionID] {
				continue
			}
			if slices.ContainsFunc(panePIDs, func(p int32) bool { return int64(p) == s.PID }) {
				hits = append(hits, s.SessionID)
			}
		}
		hits = slices.Compact(hits)
		if len(hits) != 1 {
			return "", false
		}
		return hits[0], true
	}
	if cwd == nil {
		return "", false
	}
	want := trimSlashes(*cwd)
	var hits []string
	for _, s := range active {
		if !taken[s.SessionID] && trimSlashes(s.CWD) == want {
			hits = append(hits, s.SessionID)
		}
	}
	if len(hits) != 1 {
		return "", false
	}
	return hits[0], true
}

func textOf(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, p := range c {
			m, _ := p.(map[string]any)
			if ty, isStr := m["type"].(string); isStr && ty != "text" {
				continue
			}
			if t, ok := m["text"].(string); ok {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func userQuery(v map[string]any) (string, bool) {
	if sr, present := v["synthetic_reason"]; present && sr != nil {
		return "", false
	}
	content, present := v["content"]
	if !present {
		return "", false
	}
	text := textOf(content)
	start := strings.Index(text, userQueryOpen)
	if start < 0 {
		return "", false
	}
	start += len(userQueryOpen)
	end := strings.LastIndex(text, userQueryClose)
	if end < start {
		end = len(text)
	}
	q := strings.TrimSpace(text[start:end])
	return q, q != ""
}

func ParseChatHistory(text string) []Exchange {
	var out []Exchange
	gap := false
	for _, line := range lines(text) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		v, err := serdejson.DecodeAny(line)
		if err != nil {
			gap = true
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		ty, _ := m["type"].(string)
		switch ty {
		case "user":
			gap = false
			prompt, ok := userQuery(m)
			if !ok {
				continue
			}
			if n := len(out); n > 0 {
				out[n-1].Closed = true
			}
			ex := Exchange{Prompt: prompt}
			if idx, ok := asU64(m["prompt_index"]); ok {
				ex.PromptIndex = &idx
			}
			out = append(out, ex)
		case "assistant":
			if gap || len(out) == 0 {
				continue
			}
			cur := &out[len(out)-1]
			if calls, ok := m["tool_calls"].([]any); ok && len(calls) > 0 {
				continue
			}
			reply := strings.TrimSpace(textOf(m["content"]))
			if reply != "" {
				cur.Reply = &reply
			}
			cur.Closed = true
		}
	}
	return out
}

func ReadActive(ctx context.Context, site Site, grokHome string) ([]ActiveSession, error) {
	out, err := site.ReadSmall(ctx, grokHome+"/active_sessions.json", MaxReadBytes)
	if err != nil {
		return nil, err
	}
	return ParseActive(out), nil
}

func ReadHistory(ctx context.Context, site Site, grokHome, sessionID string) (string, bool, error) {
	if !ValidSessionID(sessionID) {
		return "", false, nil
	}
	if !site.IsLocal() {
		return readHistoryRemote(ctx, site, grokHome, sessionID)
	}
	entries, err := site.Files.ReadDir(ctx, grokHome+"/sessions")
	if err != nil {
		return "", false, nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		file := grokHome + "/sessions/" + name + "/" + sessionID + "/chat_history.jsonl"
		info, err := site.Files.Lstat(ctx, file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		body, ok := transcriptread.ReadTail(ctx, site.Files, file, MaxReadBytes)
		if !ok {
			body = ""
		}
		return body, true, nil
	}
	return "", false, nil
}

func readHistoryRemote(ctx context.Context, site Site, grokHome, sessionID string) (string, bool, error) {
	script := fmt.Sprintf(
		"for d in %s/sessions/*/%s; do f=\"$d/chat_history.jsonl\"; if [ -f \"$f\" ] && [ ! -L \"$f\" ]; then printf '%%s\\n' '%s'; tail -c %d \"$f\"; break; fi; done; :",
		hosts.SHQuote(grokHome), sessionID, HistoryMark, MaxReadBytes,
	)
	out, err := site.Shell(ctx, script)
	if err != nil {
		return "", false, err
	}
	_, body, found := strings.Cut(out, HistoryMark+"\n")
	return body, found, nil
}
