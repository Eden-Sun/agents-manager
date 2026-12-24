package classify

import ()

type Footprint struct {
	Workspaces map[string]struct{}
	Tabs       map[string]struct{}
	Panes      map[string]struct{}
}
