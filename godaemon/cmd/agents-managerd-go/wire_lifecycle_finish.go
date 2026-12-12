package main

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/bgjobsobs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

func wireLifecycleFinish(c *core) error {
	if c.lcRun.peers == nil || c.lcObs.hookJobs == nil || c.lcPoll.messages == nil || c.lcPoll.spool == nil || c.hosts.conns == nil {
		return errors.New("lifecycle_finish 要排在 hosts、lifecycle_run、lifecycle_observe、lifecycle_poll 之後")
	}
	io := liveIO{c}
	jobs := &bgjobsobs.Deps{
		Counts:        c.bgCounts,
		Services:      c.residentServices,
		Reconcile:     c.lcObs.hookJobs.Reconcile,
		RetainHooks:   c.lcObs.hookJobs.RetainRuns,
		EmitBotStatus: io.emitStatus,
	}
	c.livesweep.jobs = jobs
	c.lcRun.peers.RefreshBackgroundJobs = func(ctx context.Context, run db.Run, kind string) bool {
		return jobs.Refresh(ctx, run, kind, io.ReadVisible)
	}
	c.lcRun.peers.ReadBackgroundJobs = func(ctx context.Context, run db.Run, kind string) (uint32, bool) {
		return jobs.ReadOnce(ctx, run, kind, io.ReadVisible)
	}
	c.rt.SystemMessages = systemMessages{c}
	c.hosts.conns.peers.BeforeDetect = c.resubscribeAndReplay
	c.addLocalSpoolReplay()
	return nil
}

func (c *core) resubscribeAndReplay(ctx context.Context, host string) {
	if rt := c.events.runtime; rt != nil {
		rt.SpawnGlobalForHost(ctx, host)
	} else {
		unwired("events global subscription", host)
	}
	c.lcPoll.spool.ReplayHost(ctx, host)
}

func (c *core) claudeInterruptHook(host string) (has, known bool) {
	if c.hostUp.watch == nil {
		return false, false
	}
	v, ok := c.hostUp.watch.InstalledClaudeVersion(host)
	return ok && upstreamupdate.ClaudeHasInterruptHook(&v), ok
}

type systemMessages struct{ c *core }

var _ ports.SystemMessageWriter = systemMessages{}

func (m systemMessages) PortMode() ports.Mode { return m.c.rt.Mode }

func (m systemMessages) AppendSystemMessage(ctx context.Context, bot ports.BotID, content string) error {
	return m.AppendSystemMessageIdempotent(ctx, bot, content, nil)
}

func (m systemMessages) AppendSystemMessageIdempotent(ctx context.Context, bot ports.BotID, content string, key *string) error {
	conversation, err := db.EnsureConversationID(ctx, m.c.store, bot)
	if err == nil {
		if key != nil {
			_, err = m.c.lcPoll.messages.InsertIdempotent(ctx, conversation, "system", content, "system", *key)
		} else {
			_, err = m.c.lcPoll.messages.Insert(ctx, messages.NewMessage{ConversationID: conversation, Role: "system", Content: content, Source: "system"})
		}
	}
	if err != nil {
		return ports.NewPortError(ports.PortUnavailable, err.Error())
	}
	return nil
}
