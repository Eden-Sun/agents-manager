package config

import "testing"

func TestBotKindRulesMatchAmConfig(t *testing.T) {
	if got := BotKindsList(); got != "claude, codex, grok, agy, muse, muse-claude, claude-api, openai-api" {
		t.Fatal(got)
	}
	for k, want := range map[string]bool{"claude": true, "muse-claude": true, "agy": true, "muse": true, "openai-api": true, "claude-api": true, "gemini": false, "": false} {
		if ValidBotKind(k) != want {
			t.Errorf("%q", k)
		}
	}
	if !OpenAIAPIEffortSupported("gpt-6-luna", "none") || OpenAIAPIEffortSupported("gpt-6.2-sol", "none") || OpenAIAPIEffortSupported("gpt-9", "low") {
		t.Fatal("per-model effort lists")
	}
	if !APIBotModelSupportedFor("openai-api", "gpt-6.2-sol") || APIBotModelSupportedFor("claude-api", "gpt-6.2-sol") || APIBotModelSupportedFor("claude", "claude-opus-5-5") {
		t.Fatal("per-kind model lists")
	}
	if m, e, ok := APIBotDefaults("openai-api"); !ok || m != "gpt-6.2-astra" || e != "medium" {
		t.Fatal(m, e)
	}
}
