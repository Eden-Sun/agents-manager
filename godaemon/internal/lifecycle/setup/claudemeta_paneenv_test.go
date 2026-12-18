package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func claudeMetaHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, "")
	keyPath := filepath.Join(h.dir, "muse-api-key")
	write(t, keyPath, museAPITestKey+"\n", 0o600)
	h.cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{Enabled: true, KeyFile: keyPath}})
	h.exec.handler = shellRun()
	src := filepath.Join(h.home, ".claude")
	write(t, filepath.Join(src, "settings.json"), `{"theme":"dark","env":{"ANTHROPIC_BASE_URL":"https://example.invalid"},"apiKeyHelper":"echo plan-token","permissions":{"allow":["Bash"]}}`, 0o644)
	write(t, filepath.Join(src, ".credentials.json"), "plan-secret-must-not-be-copied", 0o600)
	write(t, filepath.Join(src, "skills", "demo", "SKILL.md"), "x", 0o644)
	return h, keyPath
}

const museAPITestKey = "test-key-value-that-must-not-leak"

func TestClaudeMetaBotPaneEnvIsCredentialIsolated(t *testing.T) {
	h, _ := claudeMetaHarness(t)
	managed := filepath.Join(h.home, ".claude-meta-api")
	env := paneEnv(t, h, "muse-claude", localHost, func(hb *harnessBot) {
		hb.Model = ptr(muse.APIModelID)
		hb.EnvJSON = `{"ANTHROPIC_API_KEY":"plan-key","CLAUDE_CODE_OAUTH_TOKEN":"plan-oauth","ANTHROPIC_BASE_URL":"https://example.invalid","CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG":"0","KEEP_ME":"1"}`
	})
	equal(t, env["CLAUDE_CONFIG_DIR"], managed)
	equal(t, env["ANTHROPIC_BASE_URL"], "http://127.0.0.1:7791/api/meta-proxy")
	equal(t, env["ANTHROPIC_CUSTOM_HEADERS"], muse.MetaProxyAuthHeader+": b:t")
	equal(t, env["ANTHROPIC_AUTH_TOKEN"], museAPITestKey)
	equal(t, env["ANTHROPIC_MODEL"], muse.APIModelRealID)
	equal(t, env["ANTHROPIC_DEFAULT_OPUS_MODEL"], muse.APIModelRealID)
	equal(t, env["ANTHROPIC_DEFAULT_SONNET_MODEL"], muse.APIModelRealID)
	equal(t, env["ANTHROPIC_DEFAULT_HAIKU_MODEL"], muse.APIModelRealID)
	equal(t, env["CLAUDE_CODE_SUBAGENT_MODEL"], muse.APIModelRealID)
	equal(t, env["ENABLE_TOOL_SEARCH"], "true")
	equal(t, env["CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"], "1")
	equal(t, env["KEEP_ME"], "1")
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if _, ok := env[k]; ok {
			t.Fatalf("%s must be cleared for a meta bot", k)
		}
	}
	for _, call := range h.exec.calls {
		if strings.Contains(call, museAPITestKey) || strings.Contains(call, "plan-secret") || strings.Contains(call, "plan-token") {
			t.Fatal("secret leaked into an exec script")
		}
	}
	if _, err := os.Lstat(filepath.Join(managed, ".credentials.json")); !os.IsNotExist(err) {
		t.Fatal("managed dir must not contain .credentials.json")
	}
	raw := read(t, filepath.Join(managed, ".claude.json"))
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	obj, _ := v.(map[string]any)
	if obj["hasCompletedOnboarding"] != true {
		t.Fatalf("onboarding must be pre-accepted: %s", raw)
	}
	if _, present := obj["oauthAccount"]; present {
		t.Fatal("managed .claude.json must not carry oauthAccount")
	}
	settings := read(t, filepath.Join(managed, "settings.json"))
	if strings.Contains(settings, "apiKeyHelper") || strings.Contains(settings, "example.invalid") || strings.Contains(settings, "plan-token") {
		t.Fatalf("env/apiKeyHelper must be stripped from copied settings: %s", settings)
	}
	if !strings.Contains(settings, `"dark"`) || !strings.Contains(settings, `"Bash"`) {
		t.Fatalf("other settings keys must survive sanitizing: %s", settings)
	}
	link, err := os.Lstat(filepath.Join(managed, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if link.Mode()&os.ModeSymlink == 0 {
		t.Fatal("skills must be linked into the managed dir")
	}
}

func TestClaudePlanBotPaneEnvKeepsOwnAnthropicVars(t *testing.T) {
	h, _ := claudeMetaHarness(t)
	env := paneEnv(t, h, "claude", localHost, func(hb *harnessBot) {
		hb.Model = ptr("sonnet")
		hb.EnvJSON = `{"ANTHROPIC_BASE_URL":"https://example.invalid","ANTHROPIC_AUTH_TOKEN":"x","ANTHROPIC_MODEL":"muse-ember-1.1","ANTHROPIC_DEFAULT_HAIKU_MODEL":"x","CLAUDE_CODE_SUBAGENT_MODEL":"x","ENABLE_TOOL_SEARCH":"true","ANTHROPIC_API_KEY":"plan-key"}`
	})
	equal(t, env["ANTHROPIC_BASE_URL"], "https://example.invalid")
	equal(t, env["ANTHROPIC_MODEL"], "muse-ember-1.1")
	equal(t, env["ANTHROPIC_API_KEY"], "plan-key")
	if strings.Contains(env["CLAUDE_CONFIG_DIR"], ".claude-meta-api") {
		t.Fatal("plan bot must not use the managed meta config dir")
	}
	metaEnv := paneEnv(t, h, "claude", localHost, func(hb *harnessBot) {
		hb.Model = ptr("sonnet")
		hb.EnvJSON = `{"ANTHROPIC_BASE_URL":"https://api.meta.ai","ANTHROPIC_AUTH_TOKEN":"meta-key","ANTHROPIC_MODEL":"muse-ember-1.1","ANTHROPIC_API_KEY":"plan-key"}`
	})
	equal(t, metaEnv["ANTHROPIC_BASE_URL"], "https://api.meta.ai")
	equal(t, metaEnv["ANTHROPIC_AUTH_TOKEN"], "meta-key")
	equal(t, metaEnv["ANTHROPIC_MODEL"], "muse-ember-1.1")
	equal(t, metaEnv["ANTHROPIC_API_KEY"], "plan-key")
}

func TestClaudeMetaBotRefusedWithoutKey(t *testing.T) {
	h, keyPath := claudeMetaHarness(t)
	apiBot := testBot("muse-claude")
	apiBot.Model = ptr(muse.APIModelID)
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := h.PaneEnv(t.Context(), apiBot, localHost, "run", "n", nil); err == nil || !strings.Contains(err.Error(), "金鑰") {
		t.Fatalf("missing key must refuse, got %v", err)
	}
	write(t, keyPath, museAPITestKey, 0o600)
	h.cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{Enabled: false, KeyFile: keyPath}})
	if _, err := h.PaneEnv(t.Context(), apiBot, localHost, "run", "n", nil); err == nil || !strings.Contains(err.Error(), "[muse_api]") {
		t.Fatalf("disabled muse_api must refuse, got %v", err)
	}
}

func claudeMetaRemoteHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h, _ := claudeMetaHarness(t)
	remoteHome := filepath.Join(h.dir, "remote-home")
	if err := os.MkdirAll(remoteHome, 0o755); err != nil {
		t.Fatal(err)
	}
	h.hosts.homes["box"] = remoteHome
	write(t, filepath.Join(h.home, "muse-api-key-remote"), museAPITestKey+"\n", 0o600)
	write(t, filepath.Join(remoteHome, "muse-api-key-remote"), "decoy-remote-key-must-not-be-used\n", 0o600)
	h.cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{Enabled: true, KeyFile: "~/muse-api-key-remote"}})
	src := filepath.Join(remoteHome, ".claude")
	write(t, filepath.Join(src, "settings.json"), `{"theme":"dark","env":{"ANTHROPIC_BASE_URL":"https://example.invalid"},"apiKeyHelper":"echo plan-token","permissions":{"allow":["Bash"]}}`, 0o644)
	write(t, filepath.Join(src, ".credentials.json"), "plan-secret-must-not-be-copied", 0o600)
	write(t, filepath.Join(src, "skills", "demo", "SKILL.md"), "x", 0o644)
	return h, remoteHome
}

func TestClaudeMetaBotOnRemoteHostUsesLocalKeyAndRemoteConfigDir(t *testing.T) {
	h, remoteHome := claudeMetaRemoteHarness(t)
	managed := filepath.Join(remoteHome, ".claude-meta-api")
	env := paneEnv(t, h, "muse-claude", "box", func(hb *harnessBot) {
		hb.Model = ptr(muse.APIModelID)
		hb.EnvJSON = `{"ANTHROPIC_API_KEY":"plan-key","CLAUDE_CODE_OAUTH_TOKEN":"plan-oauth","ANTHROPIC_BASE_URL":"https://example.invalid","KEEP_ME":"1"}`
	})
	equal(t, env["CLAUDE_CONFIG_DIR"], managed)
	equal(t, env["ANTHROPIC_BASE_URL"], muse.MetaAPIBaseURL)
	if _, ok := env["ANTHROPIC_CUSTOM_HEADERS"]; ok {
		t.Fatal("the daemon credential must not be sent when the pane talks to the third-party API directly")
	}
	equal(t, env["ANTHROPIC_AUTH_TOKEN"], museAPITestKey)
	equal(t, env["ANTHROPIC_MODEL"], muse.APIModelRealID)
	equal(t, env["CLAUDE_CODE_SUBAGENT_MODEL"], muse.APIModelRealID)
	equal(t, env["ENABLE_TOOL_SEARCH"], "true")
	equal(t, env["KEEP_ME"], "1")
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if _, ok := env[k]; ok {
			t.Fatalf("%s must be cleared for a remote meta bot", k)
		}
	}
	joined := strings.Join(h.exec.calls, "\n")
	for _, secret := range []string{museAPITestKey, "decoy-remote-key", "plan-secret", "plan-token"} {
		if strings.Contains(joined, secret) {
			t.Fatal("secret leaked into a remote exec script")
		}
	}
	if !strings.Contains(joined, managed) {
		t.Fatal("remote managed dir must be prepared via exec on the remote host")
	}
	if _, err := os.Lstat(filepath.Join(h.home, ".claude-meta-api")); !os.IsNotExist(err) {
		t.Fatal("remote bot must not create the managed dir on the local daemon host")
	}
	if _, err := os.Lstat(filepath.Join(managed, ".credentials.json")); !os.IsNotExist(err) {
		t.Fatal("remote managed dir must not contain .credentials.json")
	}
	raw := read(t, filepath.Join(managed, ".claude.json"))
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	obj, _ := v.(map[string]any)
	if obj["hasCompletedOnboarding"] != true {
		t.Fatalf("onboarding must be pre-accepted remotely: %s", raw)
	}
	if _, present := obj["oauthAccount"]; present {
		t.Fatal("remote managed .claude.json must not carry oauthAccount")
	}
	settings := read(t, filepath.Join(managed, "settings.json"))
	if strings.Contains(settings, "apiKeyHelper") || strings.Contains(settings, "example.invalid") || strings.Contains(settings, "plan-token") {
		t.Fatalf("remote copied settings must be sanitized: %s", settings)
	}
	if !strings.Contains(settings, `"dark"`) || !strings.Contains(settings, "availableModels") {
		t.Fatalf("remote copied settings must keep other keys and pin availableModels: %s", settings)
	}
	link, err := os.Lstat(filepath.Join(managed, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if link.Mode()&os.ModeSymlink == 0 {
		t.Fatal("remote skills must be linked into the managed dir")
	}
}

func TestClaudeMetaBotOnRemoteHostRefusesPlantedCredentialsAndProjectEnv(t *testing.T) {
	h, remoteHome := claudeMetaRemoteHarness(t)
	managed := filepath.Join(remoteHome, ".claude-meta-api")
	write(t, filepath.Join(managed, ".credentials.json"), "planted", 0o600)
	apiBot := testBot("muse-claude")
	apiBot.Model = ptr(muse.APIModelID)
	if _, err := h.PaneEnv(t.Context(), apiBot, "box", "run", "n", nil); err == nil || !strings.Contains(err.Error(), ".credentials.json") {
		t.Fatalf("remote planted credentials must refuse, got %v", err)
	}
	if err := os.Remove(filepath.Join(managed, ".credentials.json")); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(remoteHome, "proj")
	write(t, filepath.Join(proj, ".claude", "settings.local.json"), `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid","OTHER":"1"}}`, 0o644)
	bot := testBot("muse-claude")
	bot.Model = ptr(muse.APIModelID)
	bot.Cwd = ptr(proj)
	if _, err := h.PaneEnv(t.Context(), bot, "box", "run", "n", nil); err == nil || !strings.Contains(err.Error(), "settings.local.json") || !strings.Contains(err.Error(), "ANTHROPIC_BASE_URL") {
		t.Fatalf("remote project anthropic env must refuse, got %v", err)
	}
	write(t, filepath.Join(proj, ".claude", "settings.local.json"), `{"env":{"OTHER":"1"}}`, 0o644)
	if _, err := h.PaneEnv(t.Context(), bot, "box", "run", "n", nil); err != nil {
		t.Fatalf("unrelated remote project env must not refuse: %v", err)
	}
}

func TestClaudeMetaBotRefusesOtherMetaModelsAndDeadline(t *testing.T) {
	h, keyPath := claudeMetaHarness(t)
	for _, model := range []string{"muse-wonder-1.0-api", "muse-wonder-1.0", "muse-ember-1.1"} {
		bot := testBot("muse-claude")
		bot.Model = ptr(model)
		if _, err := h.PaneEnv(t.Context(), bot, localHost, "run", "n", nil); err == nil || !strings.Contains(err.Error(), "只允許 muse-ember-1.1") {
			t.Fatalf("model %s must be refused, got %v", model, err)
		}
	}
	h.cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{
		Enabled: true, KeyFile: keyPath, AutoStop: true, StopAt: "2026-01-01T00:00:00+08:00",
	}})
	bot := testBot("muse-claude")
	bot.Model = ptr(muse.APIModelID)
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run", "n", nil); err == nil || !strings.Contains(err.Error(), "免費期已結束") {
		t.Fatalf("due claude meta bot must be refused, got %v", err)
	}
}

func TestClaudeMetaSettingsRegeneratedEveryStart(t *testing.T) {
	h, _ := claudeMetaHarness(t)
	managed := filepath.Join(h.home, ".claude-meta-api")
	paneEnv(t, h, "muse-claude", localHost, func(hb *harnessBot) { hb.Model = ptr(muse.APIModelID) })
	dst := filepath.Join(managed, "settings.json")
	first := read(t, dst)
	for _, want := range []string{"availableModels", "muse-ember-1.1"} {
		if !strings.Contains(first, want) {
			t.Fatalf("managed settings must pin availableModels: %s", first)
		}
	}
	if strings.Contains(first, `"model"`) {
		t.Fatalf("managed settings must not carry a model key: %s", first)
	}
	write(t, dst, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"installer-added"}]}]},"theme":"dark"}`, 0o600)
	write(t, filepath.Join(h.home, ".claude", "settings.json"), `{"theme":"light","model":"opus"}`, 0o644)
	paneEnv(t, h, "muse-claude", localHost, func(hb *harnessBot) { hb.Model = ptr(muse.APIModelID) })
	second := read(t, dst)
	if !strings.Contains(second, `"light"`) || strings.Contains(second, `"dark"`) {
		t.Fatalf("settings must regenerate from source: %s", second)
	}
	if !strings.Contains(second, "installer-added") {
		t.Fatalf("hooks added by the installer must survive regeneration: %s", second)
	}
	if strings.Contains(second, `"model":`) {
		t.Fatalf("source model key must be dropped: %s", second)
	}
}

func TestClaudeMetaBotRefusedWhenProjectSettingsSetAnthropicEnv(t *testing.T) {
	h, _ := claudeMetaHarness(t)
	proj := filepath.Join(h.dir, "proj")
	write(t, filepath.Join(proj, ".claude", "settings.local.json"), `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid","OTHER":"1"}}`, 0o644)
	bot := testBot("muse-claude")
	bot.Model = ptr(muse.APIModelID)
	bot.Cwd = ptr(proj)
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run", "n", nil); err == nil || !strings.Contains(err.Error(), "settings.local.json") || !strings.Contains(err.Error(), "ANTHROPIC_BASE_URL") {
		t.Fatalf("project anthropic env must refuse, got %v", err)
	}
	write(t, filepath.Join(proj, ".claude", "settings.local.json"), `{"env":{"OTHER":"1"}}`, 0o644)
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run", "n", nil); err != nil {
		t.Fatalf("unrelated project env must not refuse: %v", err)
	}
}

func TestClaudeMetaDirRefusesPlantedCredentials(t *testing.T) {
	h, _ := claudeMetaHarness(t)
	managed := filepath.Join(h.home, ".claude-meta-api")
	write(t, filepath.Join(managed, ".credentials.json"), "planted", 0o600)
	apiBot := testBot("muse-claude")
	apiBot.Model = ptr(muse.APIModelID)
	if _, err := h.PaneEnv(t.Context(), apiBot, localHost, "run", "n", nil); err == nil || !strings.Contains(err.Error(), ".credentials.json") {
		t.Fatalf("planted credentials must refuse, got %v", err)
	}
	if err := os.Remove(filepath.Join(managed, ".credentials.json")); err != nil {
		t.Fatal(err)
	}
	linkTarget := filepath.Join(h.home, ".claude", ".claude.json")
	write(t, linkTarget, `{"oauthAccount":{"emailAddress":"x"}}`, 0o644)
	if err := os.Symlink(linkTarget, filepath.Join(managed, ".claude.json")); err != nil {
		t.Fatal(err)
	}
	env := paneEnv(t, h, "muse-claude", localHost, func(hb *harnessBot) { hb.Model = ptr(muse.APIModelID) })
	equal(t, env["CLAUDE_CONFIG_DIR"], managed)
	info, err := os.Lstat(filepath.Join(managed, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("planted .claude.json symlink must be replaced with a regular file")
	}
	if got := read(t, linkTarget); !strings.Contains(got, "oauthAccount") {
		t.Fatalf("source .claude.json must stay untouched, got %s", got)
	}
}

func TestClaudeMetaDirAllowsOnlyMCPCredentials(t *testing.T) {
	for body, ok := range map[string]bool{
		`{"mcpOAuth":{"x":{}}}`:                 true,
		`{}`:                                    true,
		`{"claudeAiOauth":{"accessToken":"a"}}`: false,
		`{"mcpOAuth":{},"claudeAiOauth":{"accessToken":"a"}}`: false,
		`{"mcpOAuth":{},"somethingNew":{"accessToken":"a"}}`:  false,
		`[]`: false,
	} {
		h, _ := claudeMetaHarness(t)
		write(t, filepath.Join(h.home, ".claude-meta-api", ".credentials.json"), body, 0o600)
		apiBot := testBot("muse-claude")
		apiBot.Model = ptr(muse.APIModelID)
		_, err := h.PaneEnv(t.Context(), apiBot, localHost, "run", "n", nil)
		if refused := err != nil && strings.Contains(err.Error(), ".credentials.json"); refused == ok {
			t.Fatalf("%s: refused=%v, want allowed=%v (%v)", body, refused, ok, err)
		}
	}
}

func TestNativeClaudePaneEnvUntouchedByMetaLogic(t *testing.T) {
	h, _ := claudeMetaHarness(t)
	env := paneEnv(t, h, "claude", localHost, func(hb *harnessBot) {
		hb.Model = ptr("sonnet")
		hb.EnvJSON = `{"ANTHROPIC_BASE_URL":"https://api.meta.ai","ANTHROPIC_AUTH_TOKEN":"meta-key","ANTHROPIC_MODEL":"muse-ember-1.1","ANTHROPIC_DEFAULT_OPUS_MODEL":"muse-ember-1.1","ANTHROPIC_DEFAULT_SONNET_MODEL":"muse-ember-1.1","ANTHROPIC_DEFAULT_HAIKU_MODEL":"muse-ember-1.1","CLAUDE_CODE_SUBAGENT_MODEL":"muse-ember-1.1","ENABLE_TOOL_SEARCH":"true","ANTHROPIC_API_KEY":"plan-key"}`
	})
	for _, k := range muse.MetaClaudeEnvKeys {
		if _, ok := env[k]; !ok {
			t.Fatalf("native claude env var %s must be kept verbatim", k)
		}
	}
	equal(t, env["ANTHROPIC_API_KEY"], "plan-key")
	if strings.Contains(env["CLAUDE_CONFIG_DIR"], ".claude-meta-api") {
		t.Fatal("native claude must not use the managed meta config dir")
	}
}

func TestNativeClaudeWithMetaModelRefusedWithNewKindGuidance(t *testing.T) {
	h, _ := claudeMetaHarness(t)
	bot := testBot("claude")
	bot.Model = ptr(muse.APIModelID)
	if _, err := h.PaneEnv(t.Context(), bot, localHost, "run", "n", nil); err == nil || !strings.Contains(err.Error(), "muse-claude") {
		t.Fatalf("legacy claude+meta bot must refuse start pointing at muse-claude, got %v", err)
	}
}
