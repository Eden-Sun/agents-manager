package statusline

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func slimPayload(input, statusLine string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(input))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	delete(m, "transcript_path")
	m["hook_event_name"] = "StatusLine"
	if t := strings.TrimSpace(statusLine); t != "" {
		m["status_line"] = t
	}
	return m, true
}

func userStatuslineCommand() (string, bool) {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if strings.TrimSpace(dir) == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		dir = filepath.Join(home, ".claude")
	}
	text, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return "", false
	}
	return statuslineCommandFromSettings(text)
}

func statuslineCommandFromSettings(text []byte) (string, bool) {
	var v map[string]any
	if err := json.Unmarshal(text, &v); err != nil {
		return "", false
	}
	sl, ok := v["statusLine"].(map[string]any)
	if !ok {
		return "", false
	}
	if t, ok := sl["type"].(string); ok && t != "command" {
		return "", false
	}
	cmd, ok := sl["command"].(string)
	if !ok {
		return "", false
	}
	cmd = strings.TrimSpace(cmd)
	if cmd == "" || strings.Contains(cmd, "agents-managerd statusline") || strings.Contains(cmd, "hook.sh statusline") {
		return "", false
	}
	return cmd, true
}
