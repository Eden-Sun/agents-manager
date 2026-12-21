package core

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type Message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

func (m Message) String() string {
	return fmt.Sprintf("Message { role: %s, content: %s }", SafeLabel(m.Role), contentShape(m.Content))
}

func (m Message) GoString() string {
	return "core.Message(" + m.String() + ")"
}

func contentShape(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return fmt.Sprintf("<str len=%d>", len(x))
	case []any:
		kinds := make([]string, 0, len(x))
		for _, item := range x {
			kind := ""
			if obj, ok := item.(map[string]any); ok {
				if t, ok := obj["type"].(string); ok {
					kind = t
				}
			}
			if kind == "" {
				kinds = append(kinds, RustStrDebug("?"))
				continue
			}
			kinds = append(kinds, SafeLabel(kind))
		}
		return fmt.Sprintf("<array len=%d types=[%s]>", len(x), strings.Join(kinds, ", "))
	case map[string]any:
		return fmt.Sprintf("<object keys=%d>", len(x))
	default:
		return "<scalar>"
	}
}

type Response struct {
	ID         string `json:"id"`
	Model      string `json:"model"`
	Content    []any  `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      any    `json:"usage"`
}

func (r Response) String() string {
	return fmt.Sprintf("Response { model: %s, stop_reason: %s, content: <len=%d>, usage: <redacted> }",
		SafeLabel(r.Model), SafeLabel(r.StopReason), len(r.Content))
}

func (r Response) GoString() string {
	return "core.Response(" + r.String() + ")"
}

type Options struct {
	Model                      string
	Effort                     string
	Fast                       bool
	MaxTokens                  uint32
	CompactAtInputTokens       uint32
	ClearToolUsesAtInputTokens uint32
	ClearToolUsesKeep          uint32
	ClearToolUsesClearAtLeast  uint32
	CacheTTL1h                 bool
	WebSearch                  bool
	WebFetch                   bool
}

func DefaultOptions() Options {
	return Options{
		Model:                     config.APIBotModel,
		Effort:                    "high",
		MaxTokens:                 32_000,
		ClearToolUsesKeep:         3,
		ClearToolUsesClearAtLeast: 5000,
	}
}

func (o Options) Validate() error {
	if !config.APIBotModelSupported(o.Model) {
		return errors.New("unsupported model")
	}
	if o.Fast && !config.APIBotFastSupported(o.Model) {
		return errors.New("fast mode unsupported for model")
	}
	switch o.Effort {
	case "low", "medium", "high", "xhigh", "max":
	default:
		return errors.New("invalid effort")
	}
	if o.MaxTokens == 0 || o.MaxTokens > 64_000 {
		return errors.New("invalid output token limit")
	}
	if o.CompactAtInputTokens != 0 && (o.CompactAtInputTokens < 50_000 || o.CompactAtInputTokens > 900_000) {
		return errors.New("invalid compaction threshold")
	}
	if o.ClearToolUsesAtInputTokens != 0 && (o.ClearToolUsesAtInputTokens < 20_000 || o.ClearToolUsesAtInputTokens > 900_000) {
		return errors.New("invalid clear_tool_uses threshold")
	}
	if o.ClearToolUsesAtInputTokens != 0 {
		if o.ClearToolUsesKeep < 1 || o.ClearToolUsesKeep > 50 {
			return errors.New("invalid clear_tool_uses keep count")
		}
		if o.ClearToolUsesClearAtLeast < 1000 || o.ClearToolUsesClearAtLeast > 100_000 {
			return errors.New("invalid clear_tool_uses clear_at_least tokens")
		}
	}
	return nil
}

func LowerEffortLevel(effort string) string {
	switch lowerASCII(effort) {
	case "max":
		return "xhigh"
	case "xhigh":
		return "high"
	case "high":
		return "medium"
	case "medium", "low":
		return "low"
	default:
		return "medium"
	}
}

func ephemeral(ttl1h bool) map[string]any {
	if ttl1h {
		return map[string]any{"type": "ephemeral", "ttl": "1h"}
	}
	return map[string]any{"type": "ephemeral"}
}

func markLastBlock(content any, ttl1h bool) any {
	switch c := content.(type) {
	case string:
		if c == "" {
			return c
		}
		return []any{map[string]any{"type": "text", "text": c, "cache_control": ephemeral(ttl1h)}}
	case []any:
		blocks := make([]any, len(c))
		copy(blocks, c)
		if n := len(blocks); n > 0 {
			if last, ok := blocks[n-1].(map[string]any); ok {
				t, _ := last["type"].(string)
				if t != "thinking" && t != "redacted_thinking" {
					cp := maps.Clone(last)
					cp["cache_control"] = ephemeral(ttl1h)
					blocks[n-1] = cp
				}
			}
		}
		return blocks
	default:
		return content
	}
}

const (
	ThinkingBindingBeta   = "thinking-binding-controls-2026-08-01"
	CompactBeta           = "compact-2026-01-12"
	ContextManagementBeta = "context-management-2025-06-27"
	CompactInstructions   = "Keep the user's goal, decisions made, files and findings so far, open questions, and what remains to do."
)

func BetaHeader(options Options, messages []Message) string {
	betas := []string{ThinkingBindingBeta}
	if options.CompactAtInputTokens > 0 || IsCompactRequest(messages) {
		betas = append(betas, CompactBeta)
	}
	if options.ClearToolUsesAtInputTokens > 0 {
		betas = append(betas, ContextManagementBeta)
	}
	return strings.Join(betas, ",")
}

func IsCompactRequest(messages []Message) bool {
	if len(messages) == 0 {
		return false
	}
	last := messages[len(messages)-1]
	if last.Role != "user" {
		return false
	}
	switch c := last.Content.(type) {
	case string:
		return strings.TrimSpace(c) == "/compact"
	case []any:
		for _, b := range c {
			obj, ok := b.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := obj["type"].(string); t != "text" {
				continue
			}
			if text, ok := obj["text"].(string); ok && strings.TrimSpace(text) == "/compact" {
				return true
			}
		}
	}
	return false
}

func PruneMessagesForCompaction(messages []Message) []Message {
	mIdx, bIdx := -1, -1
	for i, m := range messages {
		blocks, ok := m.Content.([]any)
		if !ok {
			continue
		}
		for j, b := range blocks {
			if obj, ok := b.(map[string]any); ok && obj["type"] == "compaction" {
				mIdx, bIdx = i, j
			}
		}
	}
	if mIdx < 0 {
		return slices.Clone(messages)
	}

	var pruned []Message
	m := messages[mIdx]
	if blocks, ok := m.Content.([]any); ok {
		pruned = append(pruned, Message{Role: m.Role, Content: slices.Clone(blocks[bIdx:])})
	} else {
		pruned = append(pruned, m)
	}
	return append(pruned, messages[mIdx+1:]...)
}

func Request(options Options, system any, messages []Message) map[string]any {
	pruned := PruneMessagesForCompaction(messages)
	system = markLastBlock(system, options.CacheTTL1h)
	last := len(pruned) - 1
	marked := make([]Message, len(pruned))
	for i, m := range pruned {
		marked[i] = m
		if i == last || i+2 == len(pruned) {
			marked[i].Content = markLastBlock(m.Content, options.CacheTTL1h)
		}
	}

	sent := make([]any, 0, len(marked))
	for _, m := range marked {
		sent = append(sent, map[string]any{"role": m.Role, "content": m.Content})
	}

	tools := []any{
		map[string]any{"type": "bash_20250124", "name": "bash"},
		map[string]any{"type": "text_editor_20250728", "name": "str_replace_based_edit_tool"},
	}
	if options.WebSearch {
		tools = append(tools, map[string]any{"type": "web_search_20260209", "name": "web_search"})
	}
	if options.WebFetch {
		tools = append(tools, map[string]any{"type": "web_fetch_20260209", "name": "web_fetch"})
	}

	body := map[string]any{
		"model":         options.Model,
		"max_tokens":    options.MaxTokens,
		"output_config": map[string]any{"effort": options.Effort},
		"system":        system,
		"messages":      sent,
		"tools":         tools,
		"tool_choice":   map[string]any{"type": "auto"},
		"thinking": map[string]any{
			"type":          "adaptive",
			"block_binding": map[string]any{"prefix_mismatch_behavior": "drop_block"},
		},
		"stream": true,
	}
	if options.Fast {
		body["speed"] = "fast"
	}

	compact := IsCompactRequest(marked)
	edits := []any{}
	if options.CompactAtInputTokens > 0 || compact {
		trigger := options.CompactAtInputTokens
		if compact {
			trigger = 1
		}
		edits = append(edits, map[string]any{
			"type":         "compact_20260112",
			"trigger":      map[string]any{"type": "input_tokens", "value": trigger},
			"instructions": CompactInstructions,
		})
	}
	if options.ClearToolUsesAtInputTokens > 0 {
		edits = append(edits, map[string]any{
			"type":           "clear_tool_uses_20250919",
			"trigger":        map[string]any{"type": "input_tokens", "value": options.ClearToolUsesAtInputTokens},
			"keep":           map[string]any{"type": "tool_uses", "value": options.ClearToolUsesKeep},
			"clear_at_least": map[string]any{"type": "input_tokens", "value": options.ClearToolUsesClearAtLeast},
		})
	}
	if len(edits) > 0 {
		body["context_management"] = map[string]any{"edits": edits}
	}
	return body
}

var ClientToolNames = []string{"bash", "str_replace_based_edit_tool"}

type ToolCall struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Input any    `json:"input"`
}

func (r Response) Tools() ([]ToolCall, error) {
	return r.ToolsAmong(ClientToolNames)
}

func (r Response) ToolsAmong(allowed []string) ([]ToolCall, error) {
	_, usageOK := r.Usage.(map[string]any)
	if r.ID == "" || !config.APIBotModelSupported(r.Model) || !usageOK {
		return nil, errors.New("invalid response metadata")
	}
	var calls []ToolCall
	ids := map[string]struct{}{}
	for _, block := range r.Content {
		obj, ok := block.(map[string]any)
		if !ok {
			return nil, errors.New("invalid content block")
		}
		kind, ok := obj["type"].(string)
		if !ok {
			return nil, errors.New("invalid content block")
		}
		if kind != "tool_use" {
			continue
		}
		id, _ := obj["id"].(string)
		if id == "" {
			return nil, errors.New("missing tool id")
		}
		name, ok := obj["name"].(string)
		if !ok {
			return nil, errors.New("missing tool name")
		}
		if _, dup := ids[id]; dup || !slices.Contains(allowed, name) {
			return nil, errors.New("duplicate or unsupported tool")
		}
		ids[id] = struct{}{}
		input, ok := obj["input"].(map[string]any)
		if !ok {
			return nil, errors.New("invalid tool input")
		}
		calls = append(calls, ToolCall{ID: id, Name: name, Input: input})
	}
	if (r.StopReason == "tool_use") != (len(calls) > 0) {
		return nil, errors.New("stop reason and tools disagree")
	}
	return calls, nil
}

func (m Message) LogValue() slog.Value { return slog.StringValue(m.String()) }

func (r Response) LogValue() slog.Value { return slog.StringValue(r.String()) }
