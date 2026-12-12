package main

import "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrintegration"

type hostDomain struct {
	hosts     hostsWiring
	hostSvc   hostServicesWiring
	hostUp    hostUpdatesWiring
	hostHerdr hostHerdrWiring
	hostIDs   hostIdentitiesWiring
}

func (d hostDomain) wirings() []wiring {
	return []wiring{
		{"hosts", d.hosts},
		{"hostSvc", d.hostSvc},
		{"hostUp", d.hostUp},
		{"hostHerdr", d.hostHerdr},
		{"hostIDs", d.hostIDs},
	}
}

var hostAllowedNil = map[string]string{}

var hostPendingPorts = map[string]string{}

var hostLoops = map[string]string{
	"tools-detect":            "W6",
	"tools-alias-poller":      "W6",
	"host-baseline-poller":    "W6",
	"herdr-version-poller":    "W6",
	"remote-perms-poller":     "W6",
	"host-supervisor":         "W6",
	herdrintegration.LoopName: "W6",
	externalRefreshLoopName:   "W6",
}
