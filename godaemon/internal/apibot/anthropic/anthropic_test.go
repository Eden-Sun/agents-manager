package anthropic

import (
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestSessionOptionsRoundTripEveryClaudeSetting(t *testing.T) {
	options := core.Options{
		Model: config.APIBotFableModel, Effort: "xhigh", Fast: true, MaxTokens: 12_345,
		CompactAtInputTokens: 150_000, ClearToolUsesAtInputTokens: 60_000, ClearToolUsesKeep: 7,
		ClearToolUsesClearAtLeast: 9_000, CacheTTL1h: true, WebSearch: true, WebFetch: true,
	}
	neutral := SessionOptions(options)
	if neutral.Model != config.APIBotFableModel || neutral.Effort != "xhigh" || neutral.MaxOutputTokens != 12_345 {
		t.Fatalf("%+v", neutral)
	}
	if back, ok := OptionsFrom(neutral); !ok || back != options {
		t.Fatalf("%+v", back)
	}
	if _, ok := OptionsFrom(core.SessionOptions{Model: "m", Effort: "low", MaxOutputTokens: 1}); ok {
		t.Fatal("another provider's options never become a Claude request")
	}
}

func TestDefinitiveRejectionCovers4xx429529ButNotTimeoutsOr5xx(t *testing.T) {
	http := func(status uint16) *core.APIError { return &core.APIError{Code: core.CodeHTTP, Status: status} }
	for _, e := range []*core.APIError{http(400), http(413), http(529), {Code: core.CodeRateLimited}} {
		if !DefinitiveRejection(e) {
			t.Fatal(e)
		}
	}
	for _, e := range []*core.APIError{http(302), http(408), http(500), {Code: core.CodeStreamAborted}, {Code: core.CodeTimeout}, {Code: core.CodeTransportUnknown}, {Code: core.CodeInvalidResponse}} {
		if DefinitiveRejection(e) {
			t.Fatal(e)
		}
	}
}

func TestCheckpointMatchesModel(t *testing.T) {
	previous := &core.State{Responses: []core.Response{{ID: "prior", Model: config.APIBotModel}}}
	if !CheckpointMatchesModel(previous, config.APIBotFableModel) || !CheckpointMatchesModel(previous, config.APIBotModel) || CheckpointMatchesModel(previous, "unsupported-model") {
		t.Fatal("model support")
	}
	if CheckpointMatchesModel(&core.State{Responses: []core.Response{{Model: "old"}}}, config.APIBotModel) {
		t.Fatal("unsupported prior response")
	}
	for _, kind := range []string{"thinking", "redacted_thinking"} {
		orphan := &core.State{Messages: []core.Message{{Role: "assistant", Content: []any{map[string]any{"type": kind}}}}}
		if CheckpointMatchesModel(orphan, config.APIBotModel) {
			t.Fatal(kind)
		}
	}
}

func use(id string) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": "bash", "input": map[string]any{}}
}

func TestCodecAcceptsAndPairsToolCalls(t *testing.T) {
	var codec Codec
	state := &core.State{}
	response := core.Response{ID: "m", Model: config.APIBotModel, StopReason: "tool_use", Usage: map[string]any{},
		Content: []any{map[string]any{"type": "text", "text": "a"}, use("t1"), use("t2"), map[string]any{"type": "text", "text": "b"}}}
	out, err := codec.Accept(state, response)
	if err != nil || len(out.Calls) != 2 || out.Stop != (core.StopReason{Kind: core.StopOther, Other: "tool_use"}) || out.Compacted || out.ResumablePause {
		t.Fatal(out, err)
	}
	if codec.VisibleText(response) != "ab" {
		t.Fatal("visible text")
	}
	codec.PutToolResults(state, []core.ToolResult{{CallID: "t1", Output: "one"}}, nil, false)
	if ids, err := codec.UnpairedToolCalls(state); err != nil || !reflect.DeepEqual(ids, []string{"t2"}) {
		t.Fatal(ids, err)
	}
	note := "note"
	codec.PutToolResults(state, []core.ToolResult{{CallID: "t1", Output: "one"}}, &note, true)
	codec.AppendNote(state, "more")
	wantJSON(t, state.Messages[1].Content, `[{"type":"tool_result","tool_use_id":"t1","content":"one","is_error":false},{"type":"text","text":"note"},{"type":"text","text":"more"}]`)
	if codec.SettleUnpairedToolCalls(state, "not run") != 1 || codec.SettleUnpairedToolCalls(state, "not run") != 0 {
		t.Fatal("settle")
	}
	wantJSON(t, state.Messages[2].Content, `[{"type":"tool_result","tool_use_id":"t2","content":"not run","is_error":true}]`)
	if _, done := state.CompletedToolIDs["t2"]; !done {
		t.Fatal("not completed")
	}
	before := len(state.Messages)
	state.CompletedToolIDs["t1"] = struct{}{}
	if _, err := codec.Accept(state, response); err == nil || len(state.Messages) != before {
		t.Fatal("replayed tool id accepted")
	}
	if reason, bad := InvalidContentReason(response, state, config.APIBotModel); !bad || reason != "tool id already completed: t1" {
		t.Fatal(reason)
	}
	if reason, bad := InvalidContentReason(response, state, config.APIBotFableModel); !bad || reason != "response model claude-opus-5-5 != requested claude-fable-5-2" {
		t.Fatal(reason)
	}
	var many []any
	for i := range core.MaxToolCallsPerResponse + 1 {
		many = append(many, use(string(rune('A'+i))))
	}
	response.Content = many
	if reason, bad := InvalidContentReason(response, &core.State{}, config.APIBotModel); !bad || reason != "too many tool calls: 33" {
		t.Fatal(reason)
	}
	response.Content = nil
	if reason, bad := InvalidContentReason(response, &core.State{}, config.APIBotModel); !bad || reason != "tools(): stop reason and tools disagree" {
		t.Fatal(reason)
	}
}

func TestCodecPauseAndCompaction(t *testing.T) {
	var codec Codec
	state := &core.State{Messages: []core.Message{{Role: "user", Content: "old"}}}
	response := core.Response{ID: "m", Model: config.APIBotModel, StopReason: "pause_turn", Usage: map[string]any{},
		Content: []any{map[string]any{"type": "compaction"}, map[string]any{"type": "server_tool_use"}}}
	out, err := codec.Accept(state, response)
	if err != nil || !out.Compacted || !out.ResumablePause {
		t.Fatal(out, err)
	}
	codec.PruneAfterCompaction(state)
	if len(state.Messages) != 1 || state.Messages[0].Role != "assistant" {
		t.Fatal(state)
	}
}
