package preflight

import (
	"os"
	"strings"
	"testing"
)

func TestRefusalReasonsAndTheirOrderMatchTheRustSource(t *testing.T) {
	raw, err := os.ReadFile("../../../../daemon/src/api_bot/runtime.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	start := strings.Index(src, "async fn native_start_dependencies_ready(")
	end := strings.Index(src, "async fn native_start_guard(")
	if start < 0 || end < start {
		t.Fatal("native_start_dependencies_ready not found")
	}
	body := src[start:end]
	at := 0
	for _, step := range []string{
		`E::Refused("api_bot_host_offline")`,
		`super::openai::provider::configured(&cfg).is_err() { return Err(E::Refused("` + reasonOpenAINotConfigured + `"))`,
		`cfg.openai_api.api_bot.validated(cfg.openai_api.enabled).map_err(|_| E::Refused("` + reasonConfigInvalid + `"))?.ok_or(E::Refused("` + reasonOpenAINotConfigured + `"))?`,
		`if !cfg.claude_api.enabled || !cfg.claude_api.api_bot.enabled { return Err(E::Refused("` + reasonDisabled + `"))`,
		`if matches!(cap, None | Some(0)) { return Err(E::Refused("` + reasonCapMissing + `"))`,
		`cfg.claude_api.api_bot.validated(cfg.claude_api.enabled).map_err(|_| E::Refused("` + reasonConfigInvalid + `"))?.ok_or(E::Refused("` + reasonDisabled + `"))?`,
		`E::Refused("api_bot_turn_cost_cap_too_low")`,
		`if !remote && (!native_bwrap_available() || !bwrap_userns_works().await) { return Err(E::Refused("api_bot_sandbox_unavailable"))`,
		`production_dependencies(app, &bot, &project, &limits).await.map_err(|_| E::Refused("` + reasonWorkspaceUnavailable + `"))?`,
		`dependencies.key_source.snapshot().await.map_err(|_| E::Refused("` + reasonKeyUnavailable + `"))?`,
		`if key.is_empty() { return Err(E::Refused("` + reasonKeyUnavailable + `"))`,
	} {
		i := strings.Index(body[at:], step)
		if i < 0 {
			t.Fatalf("Rust preflight drifted or reordered: %s", step)
		}
		at += i + len(step)
	}
	for _, part := range []string{
		`if !native_bwrap_available() { return Err(ApiBotError::Upstream); }`,
		`cfg.claude_api.api_bot.validated(cfg.claude_api.enabled).map_err(|_| ())?.ok_or(())?;`,
		`crate::key_file::read_key(&cfg.claude_api.key_file)`,
		`cfg.openai_api.api_bot.validated(cfg.openai_api.enabled).map_err(|_| ())?.ok_or(())?;`,
		`crate::key_file::read_key(&cfg.openai_api.key_file)`,
	} {
		if !strings.Contains(src, part) {
			t.Errorf("Rust key source or tool wiring drifted: %s", part)
		}
	}
}
