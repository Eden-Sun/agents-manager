package muse

import (
	"encoding/json"
	"testing"
)

func TestTransformMetaMessagesRequestMovesToolAdditionToTools(t *testing.T) {
	body := []byte(`{"model":"muse-ember-1.1","tools":[{"name":"Bash","description":"shell","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"hi"},{"role":"system","content":[{"type":"text","text":"Available agent types"},{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"Artifact","description":"render","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}},"cache_control":{"type":"ephemeral"}}]}]}`)
	out := TransformMetaMessagesRequest(body)
	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatal(err)
	}
	tools := req["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2: %v", len(tools), tools)
	}
	if tools[1].(map[string]any)["name"] != "Artifact" {
		t.Fatalf("moved tool name = %v", tools[1])
	}
	msgs := req["messages"].([]any)
	sys := msgs[1].(map[string]any)
	blocks := sys["content"].([]any)
	if len(blocks) != 1 || blocks[0].(map[string]any)["type"] != "text" {
		t.Fatalf("system blocks = %v", blocks)
	}
}

func TestTransformMetaMessagesRequestDedupesAndFallsBackToText(t *testing.T) {
	body := []byte(`{"tools":[{"name":"Artifact","description":"x","input_schema":{"type":"object"}}],"messages":[{"role":"system","content":[{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"Artifact","description":"render","input_schema":{"type":"object"}}}}]},{"role":"system","content":[{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"Odd","description":"no schema"}}}]},{"role":"user","content":"hi"}]}`)
	out := TransformMetaMessagesRequest(body)
	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatal(err)
	}
	tools := req["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v, want deduped single Artifact", tools)
	}
	msgs := req["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2 (empty system dropped): %v", len(msgs), msgs)
	}
	blocks := msgs[0].(map[string]any)["content"].([]any)
	if len(blocks) != 1 || blocks[0].(map[string]any)["type"] != "text" {
		t.Fatalf("fallback blocks = %v", blocks)
	}
}

func TestTransformMetaMessagesRequestPassthroughWhenClean(t *testing.T) {
	body := []byte(`{"model":"muse-ember-1.1","messages":[{"role":"user","content":"hi"}]}`)
	if got := TransformMetaMessagesRequest(body); string(got) != string(body) {
		t.Fatalf("clean body changed: %s", got)
	}
	if got := TransformMetaMessagesRequest([]byte(`not json`)); string(got) != "not json" {
		t.Fatalf("invalid body changed: %s", got)
	}
}
