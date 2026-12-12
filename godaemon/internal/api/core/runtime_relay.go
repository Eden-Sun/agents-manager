package core

import "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"

type RelayRuntime struct {
	Policy    relay.Policy
	Cluster   ClusterSource
	Sessions  HostSessions
	Reconcile HostReconciler
	Followups FollowupViewer
	Relay     *relay.Deps
}

func (rt RelayRuntime) ready() bool {
	return rt.Policy != nil && rt.Cluster != nil && rt.Sessions != nil && rt.Reconcile != nil && rt.Followups != nil
}
