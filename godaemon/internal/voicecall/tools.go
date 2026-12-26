package voicecall

import (
	"encoding/json"
	"os"
	"path/filepath"
)

func ReadToolState(claudeDir string) ToolState {
	raw, err := os.ReadFile(filepath.Join(claudeDir, ".claude.json"))
	if err != nil {
		return ToolsUnknown
	}
	return ParseToolState(raw)
}

func ParseToolState(raw []byte) ToolState {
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
