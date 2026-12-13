package config

import (
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

var (
	claudeEffortList = []string{"low", "medium", "high", "xhigh", "max"}
	grokEffortList   = []string{"low", "medium", "high", "xhigh"}
	codexEffortList  = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}
	museEffortList   = []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	openAIUseEfforts = []string{"none", "low", "medium", "high", "xhigh", "max"}
)

func EffortsForKind(kind string) []string {
	switch kind {
	case "claude", kinds.MuseClaude:
		return claudeEffortList
	case "grok":
		return grokEffortList
	case "codex":
		return codexEffortList
	case "muse":
		return museEffortList
	case kinds.ClaudeAPI:
		return claudeEffortList
	case kinds.OpenAIAPI:
		return openAIUseEfforts
	}
	return nil
}

func NormalizeEffort(kind, effort string) (string, error) {
	e := strings.TrimSpace(effort)
	if e == "" {
		return "", nil
	}
	v := asciiLower(e)
	allowed := EffortsForKind(kind)
	for _, a := range allowed {
		if a == v {
			return v, nil
		}
	}
	return "", fmt.Errorf("effort for %s must be one of %s", kind, strings.Join(allowed, ", "))
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}
