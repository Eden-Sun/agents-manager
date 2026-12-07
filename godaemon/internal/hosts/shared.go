package hosts

const LocalHost = "local"

func FlaggedIn(hosts []HostCfg, host string) bool {
	if host == LocalHost {
		return false
	}
	for _, h := range hosts {
		if h.Name == host && h.SharedSession {
			return true
		}
	}
	return false
}

func TaggedLabel(base, tag string) string {
	return base + "@" + tag
}

type Owned struct {
	Workspaces map[string]bool
	Tabs       map[string]bool
	Panes      map[string]bool
}

func NewOwned() *Owned {
	return &Owned{Workspaces: map[string]bool{}, Tabs: map[string]bool{}, Panes: map[string]bool{}}
}

func (o *Owned) CoversAgent(workspaceID, tabID, paneID string) bool {
	return o.Panes[paneID] || o.Tabs[tabID] || o.Workspaces[workspaceID]
}

func (o *Owned) CoversPane(workspaceID, tabID, paneID string) bool {
	return (paneID != "" && o.Panes[paneID]) || (tabID != "" && o.Tabs[tabID]) || (workspaceID != "" && o.Workspaces[workspaceID])
}
