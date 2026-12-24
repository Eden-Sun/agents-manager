package muse

import (
	"testing"
)

func TestResolveClaudeAPIModelCoversBothAliases(t *testing.T) {
	for alias, real := range map[string]string{
		APIModelID: APIModelRealID,
	} {
		if got, api := ResolveClaudeAPIModel(alias); !api || got != real {
			t.Fatalf("%s resolved to %q api=%v", alias, got, api)
		}
		if !IsClaudeAPIModel(alias) || !IsMetaClaudeBot("muse-claude", alias) || IsMetaClaudeBot("claude", alias) {
			t.Fatalf("%s must be a meta claude bot model", alias)
		}
	}
	for _, id := range []string{"sonnet", "opus", "muse-ember-1.1", "muse-wonder-1.0", "muse-ember-1.1-api-x", ""} {
		if _, api := ResolveClaudeAPIModel(id); api {
			t.Fatalf("%q must not resolve as a claude api alias", id)
		}
	}
	if IsMetaClaudeBot("muse", APIModelID) || IsMetaClaudeBot("muse-claude", "sonnet") {
		t.Fatal("meta claude bot requires kind claude and an api alias")
	}
	if got := ClaudeAPIConfigDir("/home/u/"); got != "/home/u/.claude-meta-api" {
		t.Fatalf("managed dir = %q", got)
	}
}

func TestStripMetaClaudeEnvVariants(t *testing.T) {
	env := map[string]string{
		"ANTHROPIC_BASE_URL": "https://example.invalid", "ANTHROPIC_AUTH_TOKEN": "user-own", "ANTHROPIC_MODEL": "user-own-model",
		"ANTHROPIC_DEFAULT_OPUS_MODEL": "x", "CLAUDE_CODE_SUBAGENT_MODEL": "x", "ENABLE_TOOL_SEARCH": "true",
		"ANTHROPIC_API_KEY": "keep-for-plan", "CLAUDE_CODE_OAUTH_TOKEN": "keep-for-plan", "OTHER": "1",
	}
	StripMetaClaudeEnv(env)
	if env["ANTHROPIC_AUTH_TOKEN"] != "user-own" || env["ANTHROPIC_MODEL"] != "user-own-model" || env["ANTHROPIC_BASE_URL"] != "https://example.invalid" {
		t.Fatalf("strip must leave a plan bot's own anthropic env untouched: %v", env)
	}
	env["ANTHROPIC_BASE_URL"] = MetaAPIBaseURL
	StripMetaClaudeEnv(env)
	for _, k := range MetaClaudeEnvKeys {
		if _, ok := env[k]; ok {
			t.Fatalf("strip must remove our own %s", k)
		}
	}
	if env["ANTHROPIC_API_KEY"] != "keep-for-plan" || env["CLAUDE_CODE_OAUTH_TOKEN"] != "keep-for-plan" {
		t.Fatal("plan strip must not touch api key / oauth token")
	}
	StripAnthropicEnv(env)
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Fatal("full strip must remove ANTHROPIC_API_KEY")
	}
	if _, ok := env["CLAUDE_CODE_OAUTH_TOKEN"]; ok {
		t.Fatal("full strip must remove oauth token")
	}
	if env["OTHER"] != "1" {
		t.Fatal("unrelated keys must survive")
	}
}

func TestResolveModelMapsOnlyTheAlias(t *testing.T) {
	if real, api := ResolveModel(APIModelID); real != APIModelRealID || !api {
		t.Fatalf("alias resolved to %q api=%v", real, api)
	}
	for _, id := range []string{"muse-ember-1.1", "muse-other-2", ""} {
		if real, api := ResolveModel(id); api || real != id {
			t.Fatalf("%q resolved to %q api=%v", id, real, api)
		}
	}
	if !IsAPIModel(" " + APIModelID + " ") {
		t.Fatal("trimmed alias must be api mode")
	}
}

func TestReadLoginAnswerTreatsAPIKeyAsConfigured(t *testing.T) {
	loggedIn, known := ReadLoginAnswer(`{"allowance":null,"reason":"api_key"}`)
	if !loggedIn || !known {
		t.Fatalf("api_key answer = %v known=%v", loggedIn, known)
	}
	if loggedIn, known := ReadLoginAnswer(`{"allowance":null,"reason":"server_sent_no_usage"}`); loggedIn || known {
		t.Fatalf("no-usage answer = %v known=%v", loggedIn, known)
	}
}

func TestIsAPIBillingFailureLine(t *testing.T) {
	for _, line := range []string{
		"error: API returned 402 Payment Required",
		"muse exec: invalid api key",
		"Error: your API key was rejected",
	} {
		if !IsAPIBillingFailureLine(line) {
			t.Fatalf("billing failure not recognized: %q", line)
		}
	}
	for _, line := range []string{
		"",
		"not logged in; run muse login",
		"◆ Thinking (5s · esc to interrupt)",
		"worked for 402 seconds",
	} {
		if IsAPIBillingFailureLine(line) {
			t.Fatalf("not a billing failure: %q", line)
		}
	}
}
