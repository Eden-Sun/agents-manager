package main

type projDomain struct {
	projects  projectsWiring
	schedules schedulesWiring
}

func (d projDomain) wirings() []wiring {
	return []wiring{
		{"projects", d.projects},
		{"schedules", d.schedules},
	}
}

var projAllowedNil = map[string]string{}

var projPendingPorts = map[string]string{}

var projLoops = map[string]string{
	"schedules-poller": "W9",
	"agy-copy-sweep":   "W9",
}
