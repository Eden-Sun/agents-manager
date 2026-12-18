package setup

import (
	"reflect"
	"testing"
)

func TestClaudeBotSettingsDropConnectorsWorkflowsAndForeignMCP(t *testing.T) {
	v := ClaudeSettings("hook", "sl", false, true, "Asia/Taipei")
	if v["disableClaudeAiConnectors"] != true || v["disableWorkflows"] != true {
		t.Fatalf("connectors and workflows must be off for bot sessions: %v", v)
	}
	want := []any{map[string]any{"serverName": "codegraph"}}
	if !reflect.DeepEqual(v["allowedMcpServers"], want) {
		t.Fatalf("allowedMcpServers = %v, want only codegraph", v["allowedMcpServers"])
	}
}
