package muse

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	APIModelID          = "muse-ember-1.1-api"
	APIModelRealID      = "muse-ember-1.1"
	APIDisplayName      = "Ember 1.1（API）"
	APIModelWonderID    = "muse-wonder-1.0-api"
	APIModelWonderReal  = "muse-wonder-1.0"
	APIWonderDisplay    = "Wonder 1.0（API）"
	APIConfigDirName    = ".muse-api"
	ClaudeAPIConfigName = ".claude-meta-api"
	DefaultSmallModel   = "muse-ember-1.1"
	MetaAPIBaseURL      = "https://api.meta.ai"

	apiAuthReadyTimeout = 120 * time.Second
)

var ClaudeAPIModelIDs = []string{APIModelID, APIModelWonderID}

var MetaClaudeEnvKeys = []string{
	"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"CLAUDE_CODE_SUBAGENT_MODEL", "ENABLE_TOOL_SEARCH",
}

func ResolveClaudeAPIModel(id string) (string, bool) {
	switch strings.TrimSpace(id) {
	case APIModelID:
		return APIModelRealID, true
	case APIModelWonderID:
		return APIModelWonderReal, true
	}
	return strings.TrimSpace(id), false
}

func IsClaudeAPIModel(id string) bool {
	_, api := ResolveClaudeAPIModel(id)
	return api
}

func IsMetaClaudeBot(kind, model string) bool {
	return kind == "claude" && IsClaudeAPIModel(model)
}

func ClaudeAPIConfigDir(home string) string {
	return strings.TrimRight(home, "/") + "/" + ClaudeAPIConfigName
}

func StripMetaClaudeEnv(env map[string]string) {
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
	delete(env, "CLAUDE_CODE_OAUTH_TOKEN")
	delete(env, "CLAUDE_CODE_SUBAGENT_MODEL")
	delete(env, "ENABLE_TOOL_SEARCH")
}

func SmallModelOrDefault(small string) string {
	if real, api := ResolveClaudeAPIModel(small); strings.TrimSpace(small) != "" {
		if api {
			return real
		}
		return strings.TrimSpace(small)
	}
	return DefaultSmallModel
}

type APIConfig struct {
	Enabled    bool
	KeyFile    string
	SmallModel string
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
