package main

import "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/shimrefresh"

func wireHostShims(c *core) error {
	shims, err := shimrefresh.New(shimrefresh.Deps{
		Store: c.store, Hosts: c.hosts.auth, Exec: c.rt.HostExec, Clock: c.rt.Clock, Tasks: c.rt.BgTasks, Lifetime: c.lifetime(),
		Connected: func(host string) bool {
			st, ok := c.hosts.link.StatusOf(host)
			return ok && st.Connected
		},
		RemoteRoot: c.lcRun.run.Base.RemoteRoot,
		SetStale:   c.sup.w.Incidents.SetRemoteShimStale,
	})
	if err != nil {
		return err
	}
	c.hostSvc.shims = shims
	c.hosts.conns.peers.RefreshShims = shims.Spawn
	c.api.state.ShimRefreshRecords = true
	return nil
}
