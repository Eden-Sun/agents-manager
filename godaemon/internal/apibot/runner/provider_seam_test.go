package runner

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core/pricing"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const legacyCheckpoint = `{"messages":[{"role":"user","content":"check the repo"},{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"sig-1"},{"type":"text","text":"looking"},{"type":"tool_use","id":"toolu_1","name":"bash","input":{"command":"ls"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"a.txt\nb.txt","is_error":false}]}],"responses":[{"id":"msg_1","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"plan","signature":"sig-1"},{"type":"text","text":"looking"},{"type":"tool_use","id":"toolu_1","name":"bash","input":{"command":"ls"}}],"stop_reason":"tool_use","usage":{"input_tokens":100,"output_tokens":20,"speed":"standard","cache_creation_input_tokens":0,"cache_read_input_tokens":0}}],"api_pending":false,"tool_pending":null,"completed_tool_ids":["toolu_1"],"system":"be brief"}`

const legacyWrapUpCheckpoint = `{"messages":[{"role":"user","content":[{"type":"text","text":"refactor the module"}]},{"role":"assistant","content":[{"type":"redacted_thinking","data":"opaque-blob"},{"type":"tool_use","id":"toolu_w1","name":"str_replace_based_edit_tool","input":{"command":"view","path":"/src/lib.rs"}},{"type":"tool_use","id":"toolu_w2","name":"bash","input":{"command":"cargo test"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_w1","content":"fn main() {}","is_error":false},{"type":"tool_result","tool_use_id":"toolu_w2","content":"not executed: time limit reached","is_error":true}]}],"responses":[{"id":"msg_w1","model":"claude-opus-5-5","content":[{"type":"redacted_thinking","data":"opaque-blob"},{"type":"tool_use","id":"toolu_w1","name":"str_replace_based_edit_tool","input":{"command":"view","path":"/src/lib.rs"}},{"type":"tool_use","id":"toolu_w2","name":"bash","input":{"command":"cargo test"}}],"stop_reason":"tool_use","usage":{"input_tokens":5000,"output_tokens":300,"speed":"standard","cache_creation_input_tokens":1200,"cache_read_input_tokens":800}}],"api_pending":false,"tool_pending":null,"completed_tool_ids":["toolu_w1","toolu_w2"]}`

const goldenBody = `{"max_tokens":4096,"messages":[{"content":"check the repo","role":"user"},{"content":[{"signature":"sig-1","thinking":"plan","type":"thinking"},{"text":"looking","type":"text"},{"cache_control":{"type":"ephemeral"},"id":"toolu_1","input":{"command":"ls"},"name":"bash","type":"tool_use"}],"role":"assistant"},{"content":[{"cache_control":{"type":"ephemeral"},"content":"a.txt\nb.txt","is_error":false,"tool_use_id":"toolu_1","type":"tool_result"}],"role":"user"}],"model":"claude-opus-5-5","output_config":{"effort":"high"},"stream":true,"system":[{"cache_control":{"type":"ephemeral"},"text":"be brief","type":"text"}],"thinking":{"block_binding":{"prefix_mismatch_behavior":"drop_block"},"type":"adaptive"},"tool_choice":{"type":"auto"},"tools":[{"name":"bash","type":"bash_20250124"},{"name":"str_replace_based_edit_tool","type":"text_editor_20250728"}]}`

const goldenMessages = `[{"role":"user","content":"check the repo"},{"role":"assistant","content":[{"signature":"sig-1","thinking":"plan","type":"thinking"},{"text":"looking","type":"text"},{"id":"toolu_1","input":{"command":"ls"},"name":"bash","type":"tool_use"}]},{"role":"user","content":[{"content":"a.txt\nb.txt","is_error":false,"tool_use_id":"toolu_1","type":"tool_result"}]},{"role":"assistant","content":[{"id":"toolu_a","input":{"command":"pwd"},"name":"bash","type":"tool_use"},{"id":"toolu_b","input":{"command":"false"},"name":"bash","type":"tool_use"}]},{"role":"user","content":[{"content":"ok:toolu_a","is_error":false,"tool_use_id":"toolu_a","type":"tool_result"},{"content":"boom","is_error":true,"tool_use_id":"toolu_b","type":"tool_result"}]},{"role":"assistant","content":[{"text":"done","type":"text"}]}]`

const goldenNotice = `[{"role":"user","content":"go"},{"role":"assistant","content":[{"id":"toolu_n","input":{"command":"true"},"name":"bash","type":"tool_use"}]},{"role":"user","content":[{"content":"ok:toolu_n","is_error":false,"tool_use_id":"toolu_n","type":"tool_result"},{"text":"[AG Man] You have 2 API calls left in this turn. Stop starting new work: write a progress summary (what is done, findings so far, what remains and how to continue) as your reply.","type":"text"}]},{"role":"assistant","content":[{"text":"ok","type":"text"}]}]`

const goldenWrapBody = `{"max_tokens":2048,"messages":[{"content":[{"text":"refactor the module","type":"text"}],"role":"user"},{"content":[{"data":"opaque-blob","type":"redacted_thinking"},{"id":"toolu_w1","input":{"command":"view","path":"/src/lib.rs"},"name":"str_replace_based_edit_tool","type":"tool_use"},{"cache_control":{"ttl":"1h","type":"ephemeral"},"id":"toolu_w2","input":{"command":"cargo test"},"name":"bash","type":"tool_use"}],"role":"assistant"},{"content":[{"content":"fn main() {}","is_error":false,"tool_use_id":"toolu_w1","type":"tool_result"},{"content":"not executed: time limit reached","is_error":true,"tool_use_id":"toolu_w2","type":"tool_result"},{"cache_control":{"ttl":"1h","type":"ephemeral"},"text":"[AG Man] The time limit for this turn has been reached. Do NOT start any new action or tool call. Reply with a summary: what is done, what is not done, and how to continue.","type":"text"}],"role":"user"}],"model":"claude-opus-5-5","output_config":{"effort":"medium"},"speed":"fast","stream":true,"system":[{"cache_control":{"ttl":"1h","type":"ephemeral"},"text":"You are AG Man's API bot.","type":"text"}],"thinking":{"block_binding":{"prefix_mismatch_behavior":"drop_block"},"type":"adaptive"},"tool_choice":{"type":"auto"},"tools":[{"name":"bash","type":"bash_20250124"},{"name":"str_replace_based_edit_tool","type":"text_editor_20250728"},{"name":"web_search","type":"web_search_20260209"}]}`

const goldenWrapMessages = `[{"role":"user","content":[{"text":"refactor the module","type":"text"}]},{"role":"assistant","content":[{"data":"opaque-blob","type":"redacted_thinking"},{"id":"toolu_w1","input":{"command":"view","path":"/src/lib.rs"},"name":"str_replace_based_edit_tool","type":"tool_use"},{"id":"toolu_w2","input":{"command":"cargo test"},"name":"bash","type":"tool_use"}]},{"role":"user","content":[{"content":"fn main() {}","is_error":false,"tool_use_id":"toolu_w1","type":"tool_result"},{"content":"not executed: time limit reached","is_error":true,"tool_use_id":"toolu_w2","type":"tool_result"},{"text":"[AG Man] The time limit for this turn has been reached. Do NOT start any new action or tool call. Reply with a summary: what is done, what is not done, and how to continue.","type":"text"}]},{"role":"assistant","content":[{"text":"summary: half done","type":"text"}]}]`

const goldenWrapCheckpoint = `{"api_pending":false,"completed_tool_ids":["toolu_w1","toolu_w2"],"messages":[{"content":[{"text":"refactor the module","type":"text"}],"role":"user"},{"content":[{"data":"opaque-blob","type":"redacted_thinking"},{"id":"toolu_w1","input":{"command":"view","path":"/src/lib.rs"},"name":"str_replace_based_edit_tool","type":"tool_use"},{"id":"toolu_w2","input":{"command":"cargo test"},"name":"bash","type":"tool_use"}],"role":"assistant"},{"content":[{"content":"fn main() {}","is_error":false,"tool_use_id":"toolu_w1","type":"tool_result"},{"content":"not executed: time limit reached","is_error":true,"tool_use_id":"toolu_w2","type":"tool_result"},{"text":"[AG Man] The time limit for this turn has been reached. Do NOT start any new action or tool call. Reply with a summary: what is done, what is not done, and how to continue.","type":"text"}],"role":"user"},{"content":[{"text":"summary: half done","type":"text"}],"role":"assistant"}],"responses":[{"content":[{"data":"opaque-blob","type":"redacted_thinking"},{"id":"toolu_w1","input":{"command":"view","path":"/src/lib.rs"},"name":"str_replace_based_edit_tool","type":"tool_use"},{"id":"toolu_w2","input":{"command":"cargo test"},"name":"bash","type":"tool_use"}],"id":"msg_w1","model":"claude-opus-5-5","stop_reason":"tool_use","usage":{"cache_creation_input_tokens":1200,"cache_read_input_tokens":800,"input_tokens":5000,"output_tokens":300,"speed":"standard"}},{"content":[{"text":"summary: half done","type":"text"}],"id":"msg_2","model":"claude-opus-5-5","stop_reason":"end_turn","usage":{"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"input_tokens":120,"output_tokens":30,"speed":"standard"}}],"tool_pending":null}`

const (
	goldenHash     = "df06ad30f92e56547fb527d11768424664b304c2462d3eb10302424037f75861"
	goldenWrapHash = "4cb2dcc10cce165d8020c43fd80d52f82a517a497b174168bc164dd11b67e27d"
	goldenLastHash = "48515e5ecb21ad70c5b0323c8c53732d86c6c2f0e3e92dbd89f0fb9c303f2ace"
)

func seamOptions() core.Options {
	o := core.DefaultOptions()
	o.Model, o.MaxTokens = testModel, 4096
	return o
}

func seamEnvelope(t *testing.T, state *core.State, messages []core.Message) *core.RequestEnvelope {
	t.Helper()
	env, err := core.NewRequestEnvelope(seamOptions(), *state.System, messages)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func decodeLegacy(t *testing.T, raw string) core.State {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	state, err := DecodeState(v.(map[string]any))
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func seamResponse(content []any, reason string) core.Response {
	return core.Response{
		ID: "msg_2", Model: testModel, Content: content, StopReason: reason,
		Usage: map[string]any{"input_tokens": json.Number("120"), "output_tokens": json.Number("30"), "speed": "standard", "cache_creation_input_tokens": json.Number("0"), "cache_read_input_tokens": json.Number("0")},
	}
}

type echoTools struct{}

func (echoTools) Execute(_ context.Context, call core.ToolCall) (string, bool) {
	if call.ID == "toolu_b" {
		return "boom", false
	}
	return "ok:" + call.ID, true
}

func seamTools() echoTools { return echoTools{} }

func marshalMessages(t *testing.T, messages []core.Message) string {
	t.Helper()
	s, err := serdejson.MarshalString(messages)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestALegacyCheckpointLoadsAndEncodesToTheGoldenClaudeRequest(t *testing.T) {
	t.Parallel()
	state := decodeLegacy(t, legacyCheckpoint)
	env := seamEnvelope(t, &state, state.Messages)
	body, err := env.Body()
	if err != nil {
		t.Fatal(err)
	}
	got, err := serdejson.MarshalSortedString(body)
	if err != nil {
		t.Fatal(err)
	}
	if got != goldenBody || string(env.Wire()) != goldenBody {
		t.Fatalf("request body differs:\n%s", got)
	}
	if env.Hash() != goldenHash || env.Encoded().Hash() != goldenHash {
		t.Fatalf("hash %s", env.Hash())
	}
	if env.BetaHeader() != core.ThinkingBindingBeta {
		t.Fatalf("beta %q", env.BetaHeader())
	}
	quote, err := pricing.DirectGlobal{}.Reserve(env)
	if err != nil || quote.ReservedMicrousd != 127165 || quote.PricingVersion != "claude-opus-5-5-global-2026-11-14" {
		t.Fatalf("reserve %v %v", quote, err)
	}
	settled, err := pricing.DirectGlobal{}.Settle(env, state.Responses[0])
	if err != nil || settled.EstimatedMicrousd != 800 || settled.ActualSpeed == nil || *settled.ActualSpeed != "standard" {
		t.Fatalf("settle %v %v", settled, err)
	}
}

func TestRunningFromTheLegacyCheckpointProducesTheGoldenToolTranscript(t *testing.T) {
	t.Parallel()
	state := decodeLegacy(t, legacyCheckpoint)
	model := &scriptModel{replies: []core.Response{
		seamResponse([]any{
			map[string]any{"type": "tool_use", "id": "toolu_a", "name": "bash", "input": map[string]any{"command": "pwd"}},
			map[string]any{"type": "tool_use", "id": "toolu_b", "name": "bash", "input": map[string]any{"command": "false"}},
		}, "tool_use"),
		seamResponse([]any{textBlock("done")}, "end_turn"),
	}}
	halt, err := Run(context.Background(), anthropic.Codec{}, model, seamTools(), &memJournal{}, &state, 8)
	if err != nil || halt.Kind != HaltEndTurn {
		t.Fatalf("%v %v", halt, err)
	}
	if got := marshalMessages(t, state.Messages); got != goldenMessages {
		t.Fatalf("transcript differs:\n%s\n%s", got, goldenMessages)
	}
	last := seamEnvelope(t, &state, state.Messages[:len(state.Messages)-1])
	if last.Hash() != goldenLastHash {
		t.Fatalf("last hash %s", last.Hash())
	}
}

func TestTheTwoCallsLeftNoticeKeepsItsExactWireShape(t *testing.T) {
	t.Parallel()
	state := core.State{Messages: []core.Message{{Role: "user", Content: "go"}}}
	model := &scriptModel{replies: []core.Response{
		seamResponse([]any{map[string]any{"type": "tool_use", "id": "toolu_n", "name": "bash", "input": map[string]any{"command": "true"}}}, "tool_use"),
		seamResponse([]any{textBlock("ok")}, "end_turn"),
	}}
	if _, err := Run(context.Background(), anthropic.Codec{}, model, seamTools(), &memJournal{}, &state, 3); err != nil {
		t.Fatal(err)
	}
	if got := marshalMessages(t, state.Messages); got != goldenNotice {
		t.Fatalf("notice differs:\n%s", got)
	}
}

func TestAWrapUpRequestFromALegacyCheckpointMatchesTheGoldenRequestAndPrice(t *testing.T) {
	t.Parallel()
	state := decodeLegacy(t, legacyWrapUpCheckpoint)
	if state.System != nil {
		t.Fatal("this legacy checkpoint has no system field")
	}
	model := &scriptModel{replies: []core.Response{seamResponse([]any{textBlock("summary: half done")}, "end_turn")}}
	halt, err := RunWithWrapUp(context.Background(), anthropic.Codec{}, model, seamTools(), &memJournal{}, &state, 8, func() bool { return false }, func() bool { return true })
	if err != nil || halt.Kind != HaltTimeLimit {
		t.Fatalf("%v %v", halt, err)
	}
	if len(model.sent) != 1 {
		t.Fatalf("wrap up sends once, got %d", len(model.sent))
	}
	opts := core.DefaultOptions()
	opts.Model, opts.MaxTokens, opts.Effort, opts.Fast, opts.CacheTTL1h, opts.WebSearch = testModel, 2048, "medium", true, true, true
	system := []any{map[string]any{"type": "text", "text": "You are AG Man's API bot."}}
	env, err := core.NewRequestEnvelope(opts, system, model.sent[0])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := env.Body()
	if got, _ := serdejson.MarshalSortedString(body); got != goldenWrapBody || string(env.Wire()) != goldenWrapBody {
		t.Fatalf("wrap body differs:\n%s", got)
	}
	if env.Hash() != goldenWrapHash || env.Speed() != "fast" {
		t.Fatalf("hash %s speed %s", env.Hash(), env.Speed())
	}
	quote, err := pricing.DirectGlobal{}.Reserve(env)
	if err != nil || quote.ReservedMicrousd != 285424 || quote.PricingVersion != "claude-opus-5-5-global-2026-11-14" {
		t.Fatalf("reserve %v %v", quote, err)
	}
	settled, err := pricing.DirectGlobal{}.Settle(env, state.Responses[len(state.Responses)-1])
	if err != nil || settled.EstimatedMicrousd != 1080 || settled.ActualSpeed == nil || *settled.ActualSpeed != "standard" {
		t.Fatalf("settle %v %v", settled, err)
	}
	if got := marshalMessages(t, state.Messages); got != goldenWrapMessages {
		t.Fatalf("wrap transcript differs:\n%s", got)
	}
	saved, err := EncodeState(&state)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := serdejson.MarshalSortedString(saved); got != goldenWrapCheckpoint {
		t.Fatalf("wrap checkpoint differs:\n%s", got)
	}
}
