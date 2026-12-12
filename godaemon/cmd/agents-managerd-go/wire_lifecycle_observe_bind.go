package main

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func wireLifecycleObserveBind(c *core) error {
	send, p := c.lcSend.send, c.lcObs.peers
	if send == nil || p == nil || c.lcRun.peers == nil || c.lcRun.start == nil || c.lcRun.stop == nil || c.lcRun.alerts == nil {
		return errors.New("lifecycle_observe_bind 要排在 lifecycle_run、lifecycle_observe、lifecycle_send 之後")
	}
	busy := c.agyBusyTracker()
	relays := c.relayStore()

	p.mu.Lock()
	defer p.mu.Unlock()
	p.hosts, p.hostHomes = c.hosts.auth, c.hosts.auth
	p.sessions, p.identities = pendingSessions{c}, pendingIdentities{c}
	p.tools = obsHostTools{c}
	p.queue, p.nudges, p.owed = send.Queue, send.Nudger, send.Owed
	p.loss, p.interrupts = c.lcRun.start, c.lcRun.stop
	p.background, p.alerts = c.bgCounts, c.lcRun.alerts
	p.reconcile, p.notices = obsReconcile{c}, obsNotices{c}
	p.agyBusy, p.relays = busy, relays
	if c.run.quotaStore != nil {
		p.quotas = c.run.quotaStore
	}
	if c.run.peers.quotaIDs != nil {
		p.quotaIDs = c.run.peers.quotaIDs
	}
	return nil
}

func (c *core) agyBusyTracker() *agybusy.Tracker {
	if c.lcSend.peers.AgyBusy == nil {
		c.lcSend.peers.AgyBusy = agybusy.New(c.store, c.rt.Clock, c.lcSend.send.Held)
	}
	busy := c.lcSend.peers.AgyBusy
	c.lcRun.peers.AgyBusy = func() *agybusy.Tracker { return busy }
	return busy
}

type obsHostTools struct{ c *core }

var _ observewire.HostToolsTable = obsHostTools{}

func (t obsHostTools) HostTools(context.Context) map[string]tools.HostTools {
	out := map[string]tools.HostTools{}
	for _, host := range t.c.hosts.auth.Names() {
		if seen, known := t.c.hosts.tools.Snapshot(host); known {
			out[host] = seen
		}
	}
	return out
}

type obsLate interface{ wired() bool }

func obsOpen(peer any) bool {
	late, ok := peer.(obsLate)
	return peer == nil || ok && !late.wired()
}

type obsReconcile struct{ c *core }

var _ observewire.DeferredPasses = obsReconcile{}

func (r obsReconcile) wired() bool { return r.c.reconcileRunner() != nil }

func (r obsReconcile) ScheduleDeferredPass(host string) {
	if runner := r.c.reconcileRunner(); runner != nil {
		runner.ScheduleDeferredPass(host)
		return
	}
	obsPeerMissing("reconcile")
}

type obsNotices struct{ c *core }

var _ observewire.CodexNoticeScheduler = obsNotices{}

func (n obsNotices) wired() bool { return n.c.lcRun.peers.ScheduleCodexNoticeCapture != nil }

func (n obsNotices) ScheduleCodexNoticeCapture(bot ports.BotID, run ports.RunID) {
	if schedule := n.c.lcRun.peers.ScheduleCodexNoticeCapture; schedule != nil {
		schedule(bot, run)
		return
	}
	obsPeerMissing("notices")
}
