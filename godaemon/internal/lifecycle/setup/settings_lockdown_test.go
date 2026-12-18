package setup

import "testing"

func TestClaudeBotSettingsDropConnectorsAndWorkflows(t *testing.T) {
	v := ClaudeSettings("hook", "sl", false, true, "Asia/Taipei")
	if v["disableClaudeAiConnectors"] != true || v["disableWorkflows"] != true {
		t.Fatalf("connectors and workflows must be off for bot sessions: %v", v)
	}
	if _, ok := v["allowedMcpServers"]; ok {
		t.Fatalf("bot settings must not allowlist MCP servers: %v", v["allowedMcpServers"])
	}
}
