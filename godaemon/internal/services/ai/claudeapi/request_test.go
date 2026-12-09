package claudeapi

import (
	"strings"
	"testing"
)

func TestRequestBodyHasNoSamplingParamsAndSortedKeys(t *testing.T) {
	r := Request{Model: "claude-haiku-5-5", MaxTokens: 10, Prompt: "p"}
	got, err := r.Body()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"max_tokens":10,"messages":[{"content":"p","role":"user"}],"model":"claude-haiku-5-5"}`
	if string(got) != want {
		t.Fatalf("body = %s\nwant    %s", got, want)
	}
}

func TestRequestBodyCarriesSystemEffortAndSchema(t *testing.T) {
	sys := "sys"
	r := Request{
		Model:     "claude-sonnet-5-5",
		Effort:    "high",
		MaxTokens: 300,
		System:    &sys,
		Format:    map[string]any{"type": "object"},
		Prompt:    "hello",
	}
	got, err := r.Body()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"max_tokens":300,"messages":[{"content":"hello","role":"user"}],"model":"claude-sonnet-5-5","output_config":{"effort":"high","format":{"schema":{"type":"object"},"type":"json_schema"}},"system":"sys"}`
	if string(got) != want {
		t.Fatalf("body = %s\nwant    %s", got, want)
	}
}

func TestRequestDebugHidesTheKey(t *testing.T) {
	r := Request{Endpoint: "https://api.anthropic.com/v1/messages", Key: "sk-ant-secret", Model: "claude-haiku-5-5"}
	if strings.Contains(r.String(), "sk-ant-secret") {
		t.Fatal("key leaked into the request string")
	}
}
