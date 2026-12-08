package anthropic

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const (
	ID               = "anthropic"
	OfficialHost     = "api.anthropic.com"
	OfficialEndpoint = "https://api.anthropic.com/v1/messages"
)

type Extras struct {
	Fast                       bool
	CompactAtInputTokens       uint32
	ClearToolUsesAtInputTokens uint32
	ClearToolUsesKeep          uint32
	ClearToolUsesClearAtLeast  uint32
	CacheTTL1h                 bool
	WebSearch                  bool
	WebFetch                   bool
}

func SessionOptions(o core.Options) core.SessionOptions {
	return core.SessionOptions{
		Model:           o.Model,
		Effort:          o.Effort,
		MaxOutputTokens: o.MaxTokens,
		Extras: Extras{
			Fast:                       o.Fast,
			CompactAtInputTokens:       o.CompactAtInputTokens,
			ClearToolUsesAtInputTokens: o.ClearToolUsesAtInputTokens,
			ClearToolUsesKeep:          o.ClearToolUsesKeep,
			ClearToolUsesClearAtLeast:  o.ClearToolUsesClearAtLeast,
			CacheTTL1h:                 o.CacheTTL1h,
			WebSearch:                  o.WebSearch,
			WebFetch:                   o.WebFetch,
		},
	}
}

func OptionsFrom(s core.SessionOptions) (core.Options, bool) {
	x, ok := s.Extras.(Extras)
	if !ok {
		return core.Options{}, false
	}
	return core.Options{
		Model:                      s.Model,
		Effort:                     s.Effort,
		Fast:                       x.Fast,
		MaxTokens:                  s.MaxOutputTokens,
		CompactAtInputTokens:       x.CompactAtInputTokens,
		ClearToolUsesAtInputTokens: x.ClearToolUsesAtInputTokens,
		ClearToolUsesKeep:          x.ClearToolUsesKeep,
		ClearToolUsesClearAtLeast:  x.ClearToolUsesClearAtLeast,
		CacheTTL1h:                 x.CacheTTL1h,
		WebSearch:                  x.WebSearch,
		WebFetch:                   x.WebFetch,
	}, true
}

func blockType(block any) string {
	m, _ := objectOf(block)
	kind, _ := stringOf(m, "type")
	return kind
}

func hasBlock(r core.Response, kind string) bool {
	return slices.ContainsFunc(r.Content, func(b any) bool { return blockType(b) == kind })
}

type Codec struct{}

var _ core.Codec = Codec{}

func (Codec) Accept(state *core.State, response core.Response) (core.TurnOutput, error) {
	calls, err := response.ToolsAmong(core.ClientToolNames)
	if err != nil || len(calls) > core.MaxToolCallsPerResponse || slices.ContainsFunc(calls, func(c core.ToolCall) bool {
		_, done := state.CompletedToolIDs[c.ID]
		return done
	}) {
		return core.TurnOutput{}, core.ErrInvalidResponse
	}
	var stop core.StopReason
	switch response.StopReason {
	case "end_turn":
		stop.Kind = core.StopEndTurn
	case "refusal":
		stop.Kind = core.StopRefusal
	case "max_tokens":
		stop.Kind = core.StopMaxTokens
	default:
		stop = core.StopReason{Kind: core.StopOther, Other: response.StopReason}
	}
	out := core.TurnOutput{
		Calls:          calls,
		Stop:           stop,
		Compacted:      hasBlock(response, "compaction"),
		ResumablePause: response.StopReason == "pause_turn" && hasBlock(response, "server_tool_use"),
	}
	state.Messages = append(state.Messages, core.Message{Role: "assistant", Content: slices.Clone(response.Content)})
	state.Responses = append(state.Responses, response)
	return out, nil
}

func toolResult(id, content string, isError bool) map[string]any {
	return map[string]any{"type": "tool_result", "tool_use_id": id, "content": content, "is_error": isError}
}

func textBlock(text string) map[string]any { return map[string]any{"type": "text", "text": text} }

func (Codec) PutToolResults(state *core.State, results []core.ToolResult, note *string, replaceLast bool) {
	blocks := make([]any, 0, len(results)+1)
	for _, r := range results {
		blocks = append(blocks, toolResult(r.CallID, r.Output, r.IsError))
	}
	if note != nil {
		blocks = append(blocks, textBlock(*note))
	}
	if replaceLast {
		state.Messages[len(state.Messages)-1].Content = blocks
		return
	}
	state.Messages = append(state.Messages, core.Message{Role: "user", Content: blocks})
}

func (Codec) AppendNote(state *core.State, note string) {
	if len(state.Messages) == 0 {
		return
	}
	last := &state.Messages[len(state.Messages)-1]
	if blocks, ok := last.Content.([]any); ok && last.Role == "user" {
		last.Content = append(slices.Clip(blocks), textBlock(note))
	}
}

func (Codec) PruneAfterCompaction(state *core.State) {
	state.Messages = core.PruneMessagesForCompaction(state.Messages)
}

func (Codec) VisibleText(response core.Response) string {
	var text strings.Builder
	for _, block := range response.Content {
		if blockType(block) == "text" {
			m, _ := objectOf(block)
			part, _ := stringOf(m, "text")
			text.WriteString(part)
		}
	}
	return text.String()
}

func (Codec) UnpairedToolCalls(state *core.State) ([]string, error) {
	var declared []string
	returned := map[string]struct{}{}
	for _, message := range state.Messages {
		blocks, _ := message.Content.([]any)
		for _, block := range blocks {
			m, _ := objectOf(block)
			switch kind := blockType(block); {
			case message.Role == "assistant" && kind == "tool_use":
				id, ok := stringOf(m, "id")
				if !ok {
					return nil, core.ErrInvalidResponse
				}
				declared = append(declared, id)
			case message.Role == "user" && kind == "tool_result":
				id, ok := stringOf(m, "tool_use_id")
				if !ok {
					return nil, core.ErrInvalidResponse
				}
				returned[id] = struct{}{}
			}
		}
	}
	return slices.DeleteFunc(declared, func(id string) bool {
		_, ok := returned[id]
		return ok
	}), nil
}

func (c Codec) SettleUnpairedToolCalls(state *core.State, note string) int {
	unpaired, err := c.UnpairedToolCalls(state)
	if err != nil || len(unpaired) == 0 {
		return 0
	}
	blocks := make([]any, 0, len(unpaired))
	if state.CompletedToolIDs == nil {
		state.CompletedToolIDs = map[string]struct{}{}
	}
	for _, id := range unpaired {
		blocks = append(blocks, toolResult(id, note, true))
		state.CompletedToolIDs[id] = struct{}{}
	}
	state.Messages = append(state.Messages, core.Message{Role: "user", Content: blocks})
	return len(unpaired)
}

func CheckpointMatchesModel(state *core.State, model string) bool {
	if !config.APIBotModelSupported(model) {
		return false
	}
	if slices.ContainsFunc(state.Responses, func(r core.Response) bool { return !config.APIBotModelSupported(r.Model) }) {
		return false
	}
	return len(state.Responses) > 0 || !slices.ContainsFunc(state.Messages, func(m core.Message) bool {
		blocks, _ := m.Content.([]any)
		return slices.ContainsFunc(blocks, func(b any) bool {
			kind := blockType(b)
			return kind == "thinking" || kind == "redacted_thinking"
		})
	})
}

func DefinitiveRejection(err *core.APIError) bool {
	switch err.Code {
	case core.CodeRateLimited:
		return true
	case core.CodeHTTP:
		return err.Status >= 400 && err.Status < 500 && err.Status != 408 || err.Status == 529
	case core.CodeInvalidRequest, core.CodeCancelled, core.CodeTimeout, core.CodeTransportUnknown,
		core.CodeStreamAborted, core.CodeTooLarge, core.CodeInvalidResponse, core.CodeInvalidResponseDetail:
		return false
	default:
		return false
	}
}

func InvalidContentReason(resp core.Response, durable *core.State, model string) (string, bool) {
	if resp.Model != model {
		return fmt.Sprintf("response model %s != requested %s", resp.Model, model), true
	}
	calls, err := resp.Tools()
	if err != nil {
		return "tools(): " + err.Error(), true
	}
	if len(calls) > core.MaxToolCallsPerResponse {
		return fmt.Sprintf("too many tool calls: %d", len(calls)), true
	}
	for _, c := range calls {
		if _, done := durable.CompletedToolIDs[c.ID]; done {
			return "tool id already completed: " + c.ID, true
		}
	}
	return "", false
}
