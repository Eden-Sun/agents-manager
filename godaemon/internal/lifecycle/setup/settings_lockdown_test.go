package setup

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestClaudeBotSettingsDropConnectorsAndWorkflows(t *testing.T) {
	v := ClaudeSettings("hook", "sl", false, true, "Asia/Taipei")
	if v["disableClaudeAiConnectors"] != true || v["disableWorkflows"] != true {
		t.Fatalf("connectors and workflows must be off for bot sessions: %v", v)
	}
	if _, ok := v["allowedMcpServers"]; ok {
		t.Fatalf("bot settings must not allowlist MCP servers: %v", v["allowedMcpServers"])
	}
}

func TestOnlyManagerAndSpecialistBotsGetClaudeAiConnectors(t *testing.T) {
	for _, role := range []string{"", "manager", "specialist", "executor", "advisor", "scheduler"} {
		bot := testBot("claude")
		if role != "" {
			bot.Role = &role
		}
		off := role != "manager" && role != "specialist"
		v := remoteClaudeSettings(remotePaths("/k.sh"), bot, "Asia/Taipei", false)
		if v["disableClaudeAiConnectors"] != off || v["disableWorkflows"] != true {
			t.Errorf("role %q: connectors off=%v workflows off=%v", role, v["disableClaudeAiConnectors"], v["disableWorkflows"])
		}
	}
}

func TestTheLocalSettingsFileFollowsTheBotRole(t *testing.T) {
	h := newHarness(t, "")
	bot := testBot("claude")
	role := "manager"
	bot.Role = &role
	if _, err := h.InjectedArgs(t.Context(), bot, localProject(), nil); err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(read(t, filepath.Join(h.Meta.DataDir(), "bots", "b", "claude-settings.json"))), &v); err != nil {
		t.Fatal(err)
	}
	if v["disableClaudeAiConnectors"] != false || v["disableWorkflows"] != true {
		t.Fatal(v)
	}
}
