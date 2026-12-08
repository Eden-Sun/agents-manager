package classify

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func TestFootprintCoversAgentByPaneTabOrWorkspace(t *testing.T) {
	fp := Footprint{
		Workspaces: map[string]struct{}{"ws-1": {}},
		Tabs:       map[string]struct{}{"tab-1": {}},
		Panes:      map[string]struct{}{"pane-1": {}},
	}
	for _, c := range []struct {
		name string
		a    herdr.AgentInfo
		want bool
	}{
		{"pane", herdr.AgentInfo{PaneID: "pane-1", TabID: "x", WorkspaceID: "x"}, true},
		{"tab", herdr.AgentInfo{PaneID: "x", TabID: "tab-1", WorkspaceID: "x"}, true},
		{"workspace", herdr.AgentInfo{PaneID: "x", TabID: "x", WorkspaceID: "ws-1"}, true},
		{"other", herdr.AgentInfo{PaneID: "x", TabID: "x", WorkspaceID: "x"}, false},
	} {
		if got := fp.CoversAgent(c.a); got != c.want {
			t.Errorf("CoversAgent(%s) = %v, want %v", c.name, got, c.want)
		}
	}
	if !fp.CoversPane(decodeFixture(t, `{"pane_id":"pane-1"}`)) {
		t.Error("CoversPane by pane_id = false")
	}
	if !fp.CoversPane(decodeFixture(t, `{"pane_id":"x","tab_id":"tab-1"}`)) {
		t.Error("CoversPane by tab_id = false")
	}
	if fp.CoversPane(decodeFixture(t, `{"pane_id":"x","tab_id":"x","workspace_id":"x"}`)) {
		t.Error("CoversPane matched an unrelated pane")
	}
}
