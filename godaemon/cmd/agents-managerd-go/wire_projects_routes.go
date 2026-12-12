package main

import (
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/lineage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/peers"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/projgit"
)

func wireProjectRoutes(c *core) error {
	wireProjectGit(c)
	wireProjectPeers(c)
	wireProjectLineage(c)
	wireBotMessages(c)
	return nil
}

func wireProjectGit(c *core) {
	svc, err := projgit.New(projgit.Deps{DB: c.conn, Auth: c.hosts.auth, Exec: c.rt.HostExec, Remote: c.remoteHostCfg})
	if err != nil {
		projgit.Reset()
		slog.Info("projgit 群組維持轉 Rust", "reason", err)
		return
	}
	projgit.Configure(svc)
	c.onShutdown = append(c.onShutdown, projgit.Reset)
}

func wireProjectPeers(c *core) {
	problem := projectsModeProblem(c.rt.Mode, "HerdrPort", c.rt.HerdrPort)
	if problem == "" {
		problem = c.peersQuotaProblem()
	}
	if problem != "" {
		peers.Reset()
		slog.Info("peers 群組維持轉 Rust", "reason", problem)
		return
	}
	clusters := c.api.relay.cluster.deps
	if !peers.Configure(peers.Deps{
		Store: c.store, Clusters: clusters, Deputy: c.api.relay.deps, Agents: c.rt.HerdrPort, Hosts: c.hosts.auth,
		Quotas: c.run.quotaStore, Identities: clusters.Identities, Clock: c.rt.Clock,
	}) {
		slog.Info("peers 群組維持轉 Rust", "reason", "依賴不齊")
		return
	}
	c.onShutdown = append(c.onShutdown, peers.Reset)
}

func (c *core) peersQuotaProblem() string {
	if gap := c.api.relay.cluster.RouteGap(""); gap != "" {
		return gap + " 還沒接上"
	}
	p := c.lcObs.peers
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.quotas != c.run.quotaStore {
		return "observe 與 runners 用的不是同一顆 quota.Store"
	}
	return ""
}

func wireProjectLineage(c *core) {
	lineage.ConfigureTools(c.hosts.tools)
	lineage.SetSessionTotals(c.lcTurn.ledger.PromptCache())
	c.onShutdown = append(c.onShutdown, lineage.ResetTools, func() { lineage.SetSessionTotals(nil) })
}
