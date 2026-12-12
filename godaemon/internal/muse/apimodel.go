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
	APIModelID       = "muse-ember-1.1-api"
	APIModelRealID   = "muse-ember-1.1"
	APIDisplayName   = "Ember 1.1（API）"
	APIConfigDirName = ".muse-api"

	apiAuthReadyTimeout = 120 * time.Second
)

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
	script := "[ -f " + hosts.SHQuote(authFilePath(configHome)) + " ] && exit 0\n" +
		ConfigHomeVar + "=" + hosts.SHQuote(configHome) +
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
