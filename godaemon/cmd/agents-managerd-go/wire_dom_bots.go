package main

type botsDomain struct {
	api     apiWiring
	pending apiPendingWiring
}

func (d botsDomain) wirings() []wiring {
	return []wiring{
		{"api", d.api},
		{"pending", d.pending},
	}
}

var botsAllowedNil = map[string]string{}

var botsPendingPorts = map[string]string{}

var botsLoops = map[string]string{}
