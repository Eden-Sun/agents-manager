package voicecall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func ReadToolState(claudeDir string) ToolState {
	raw, err := os.ReadFile(filepath.Join(claudeDir, ".claude.json"))
	if err != nil {
		return ToolsUnknown
	}
	return parseToolState(raw)
}

func parseToolState(raw []byte) ToolState {
	var saved struct {
		WhileLocked bool `json:"voiceRequestsWhileLocked"`
	}
	if json.Unmarshal(raw, &saved) != nil {
		return ToolsUnknown
	}
	if saved.WhileLocked {
		return ToolsAllowed
	}
	return ToolsBlocked
}

func ToolStateScript(file string) string {
	f := hosts.SHQuote(file)
	return "[ -r " + f + " ] || exit 1\nif grep -Eq '\"voiceRequestsWhileLocked\"[[:space:]]*:[[:space:]]*true' " + f + "; then echo allowed; else echo blocked; fi\n"
}

func ToolStateOf(answer string) ToolState {
	switch strings.TrimSpace(answer) {
	case "allowed":
		return ToolsAllowed
	case "blocked":
		return ToolsBlocked
	}
	return ToolsUnknown
}
