package classify

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type Footprint struct {
	Workspaces map[string]struct{}
	Tabs       map[string]struct{}
	Panes      map[string]struct{}
}

func (f Footprint) CoversAgent(a herdr.AgentInfo) bool {
	return has(f.Panes, a.PaneID) || has(f.Tabs, a.TabID) || has(f.Workspaces, a.WorkspaceID)
}

func (f Footprint) CoversPane(p any) bool {
	if v, ok := str(member(p, "pane_id")); ok && has(f.Panes, v) {
		return true
	}
	if v, ok := str(member(p, "tab_id")); ok && has(f.Tabs, v) {
		return true
	}
	v, ok := str(member(p, "workspace_id"))
	return ok && has(f.Workspaces, v)
}

func has(set map[string]struct{}, key string) bool {
	_, ok := set[key]
	return ok
}
