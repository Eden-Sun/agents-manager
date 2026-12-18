package muse

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	APIModelID          = "muse-ember-1.1-api"
	APIModelRealID      = "muse-ember-1.1"
	APIDisplayName      = "Ember 1.1（API）"
	APIConfigDirName    = ".muse-api"
	ClaudeAPIConfigName = ".claude-meta-api"
	MetaAPIBaseURL      = "https://api.meta.ai"
	MetaProxyAuthHeader = "X-AM-Meta-Proxy"

	apiAuthReadyTimeout = 120 * time.Second
)

var ClaudeAPIModelIDs = []string{APIModelID}

var MetaClaudeEnvKeys = []string{
	"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"CLAUDE_CODE_SUBAGENT_MODEL", "ENABLE_TOOL_SEARCH",
}

func ResolveClaudeAPIModel(id string) (string, bool) {
	if strings.TrimSpace(id) == APIModelID {
		return APIModelRealID, true
	}
	return strings.TrimSpace(id), false
}

func ForbiddenMetaModel(kind, model string) bool {
	m := strings.TrimSpace(model)
	if cut, _, _ := strings.Cut(m, "["); cut != m {
		m = strings.TrimSpace(cut)
	}
	m = asciiLower(m)
	if kind == "claude" {
		return strings.HasPrefix(m, "muse-")
	}
	if kind == Kind {
		return IsAPIModel(m) || (strings.HasPrefix(m, "muse-") && strings.HasSuffix(m, "-api"))
	}
	if m == "" || IsClaudeAPIModel(m) || IsAPIModel(m) {
		return false
	}
	if kind == kinds.MuseClaude {
		return strings.HasPrefix(m, "muse-")
	}
	return false
}

func ForbiddenMetaMessage(kind, model string) string {
	if kind == "claude" {
		return "拒絕：原生 claude 不使用 Meta API 模型（" + strings.TrimSpace(model) + "）；請改用 kind muse-claude 建立 Muse (Claude) bot"
	}
	if kind == Kind {
		return "拒絕：muse 不使用 Meta API 模型（" + strings.TrimSpace(model) + "）；Meta API 只走 Muse (Claude)，請改用 kind muse-claude 建立 Muse (Claude) bot"
	}
	return "拒絕：走 Meta API 只允許 muse-ember-1.1（alias muse-ember-1.1-api）；其他 Meta 模型（" + strings.TrimSpace(model) + "）可能被計費，一律拒絕"
}

func IsClaudeAPIModel(id string) bool {
	_, api := ResolveClaudeAPIModel(id)
	return api
}

func IsMetaClaudeBot(kind, model string) bool {
	return kind == kinds.MuseClaude && IsClaudeAPIModel(model)
}

func ClaudeAPIConfigDir(home string) string {
	return strings.TrimRight(home, "/") + "/" + ClaudeAPIConfigName
}

var AnthropicBadEnvKeys = []string{
	"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS",
	"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
}

func StripMetaClaudeEnv(env map[string]string) {
	if env["ANTHROPIC_BASE_URL"] != MetaAPIBaseURL {
		return
	}
	for _, k := range MetaClaudeEnvKeys {
		delete(env, k)
	}
}

func StripAnthropicEnv(env map[string]string) {
	for k := range env {
		if strings.HasPrefix(k, "ANTHROPIC_") {
			delete(env, k)
		}
	}
	for _, k := range AnthropicBadEnvKeys {
		delete(env, k)
	}
	delete(env, "CLAUDE_CODE_SUBAGENT_MODEL")
	delete(env, "ENABLE_TOOL_SEARCH")
}

type APIConfig struct {
	Enabled bool
	KeyFile string
}

func ResolveModel(id string) (string, bool) {
	if strings.TrimSpace(id) == APIModelID {
		return APIModelRealID, true
	}
	return strings.TrimSpace(id), false
}

func IsAPIModel(id string) bool {
	_, api := ResolveModel(id)
	return api
}

func APIConfigHome(home string) string {
	return strings.TrimRight(home, "/") + "/" + APIConfigDirName
}

func authFilePath(configHome string) string {
	return configHome + "/muse/auth.json"
}

func APIAuthFilePath(home string) string {
	return authFilePath(APIConfigHome(home))
}

func PrepareAPIKey(ctx context.Context, exec ports.HostExecPort, fence ports.HostFence, home string, key []byte) error {
	configHome := APIConfigHome(home)
	script := ConfigHomeVar + "=" + hosts.SHQuote(configHome) +
		" MUSE_NO_AUTO_UPDATE=1 muse auth set --api-key-stdin\n"
	run, cancel := context.WithTimeout(ctx, apiAuthReadyTimeout)
	defer cancel()
	res, err := exec.Exec(run, fence, script, key)
	if err != nil {
		return errors.New("muse API 金鑰準備失敗")
	}
	if res.ExitCode != 0 {
		return errors.New("muse API 金鑰準備失敗")
	}
	return nil
}

func IsAPIBillingFailureLine(text string) bool {
	t := asciiLower(strings.TrimSpace(text))
	if t == "" || strings.Contains(t, "\n") {
		return false
	}
	if strings.Contains(t, "402") && (strings.Contains(t, "error") || strings.Contains(t, "api") || strings.Contains(t, "payment") || strings.Contains(t, "billing")) {
		return true
	}
	return strings.Contains(t, "api key") && (strings.Contains(t, "invalid") || strings.Contains(t, "rejected") || strings.Contains(t, "unauthorized"))
}

const APIBillingProblemMessage = "Meta API 帳單或金鑰有問題"
