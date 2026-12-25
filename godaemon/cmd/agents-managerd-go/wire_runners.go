package main

import (
	"context"
	"database/sql"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/remotepurge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/remotetrash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
)

type runnersPeers struct {
	quotaIDs    quota.Identities
	quotaHosts  quota.Hosts
	quotaPush   rq.QuotaPushClearer
	judgeNoter  rq.ClearedNoter
	creditEvery time.Duration
}

var runnersPeersOf = coreRunnersPeers

type runnersWiring struct {
	intents     *intents.Store
	intentStore runwire.IntentStore
	restartHold runwire.RestartHold
	kindPrefs   runwire.KindPrefs
	modelsCache *runaux.ModelsCache
	promptCache *promptcache.Store
	relayLocks  *relay.Locks
	spawnGate   *relay.Gate
	quotaCache  quota.SQLCache
	quotaStore  *quota.Store
	quota       lateQuota
	limits      lateLimits
	peers       runnersPeers

	translate     *msgtranslate.Service
	models        *runaux.Models
	modelsRefresh *runaux.Refresher
	agyProbes     *rq.AgyProbes
	agy           *rq.AgyDeps
	pollers       quotaPollers
	probes        *quotaRun
	remoteTrash   *remotetrash.Trash
	remotePurge   *remotepurge.Sweeper
	reconcile     reconcileRun
	maintenance   *sql.DB
}

func wireRunners(c *core) error {
	store := &intents.Store{Core: c.store, Inbox: intents.SupervisorInbox{}}
	cache := quota.SQLCache{DB: c.conn}
	c.run = runnersWiring{
		intents:     store,
		intentStore: runwire.IntentStore{Store: store},
		restartHold: runwire.RestartHold{Holds: c.holds},
		kindPrefs:   runwire.KindPrefs{Store: c.store},
		modelsCache: runaux.NewModelsCache(c.rt.Clock),
		promptCache: promptcache.New(c.rt.Clock),
		relayLocks:  relay.NewLocks(),
		spawnGate:   relay.NewGate(),
		quotaCache:  cache,
		quota:       lateQuota{rt: &c.rt},
		limits:      lateLimits{store: c.store, run: &c.run, onPhone: c.holds.OnPhone},
	}
	c.run.peers = runnersPeersOf(c)
	c.run.quotaStore = quota.NewStore(c.dataRoot(), c.run.peers.quotaIDs, c.run.peers.quotaHosts, cache, func(kind string, payload map[string]any) {
		c.runnerEmit(c.lifetime(), kind, payload)
	})
	wireRunnersModels(c)
	wireRunnersQuota(c)
	wireRunnersPush(c)
	wireRunnersMemstat(c)
	if err := wireRunnersDB(c); err != nil {
		return err
	}
	wireRunnersBuilds(c)
	wireRunnersDefaultSession(c)
	wireRunnersRemotePurge(c)
	if err := wireRunnersReconcile(c); err != nil {
		return err
	}
	wireBackgroundStuck(c)
	return nil
}

func runnersUnwired(what string) error {
	return ports.NewPortError(ports.PortUnavailable, "runners: "+what+" is not wired")
}

type lateQuota struct{ rt *ports.RuntimeSet }

var _ ports.QuotaAccess = lateQuota{}

func (p lateQuota) PortMode() ports.Mode { return p.rt.Mode }

func (q lateQuota) access() (ports.QuotaAccess, error) {
	if q.rt == nil || q.rt.QuotaAccess == nil {
		return nil, runnersUnwired("RuntimeSet.QuotaAccess")
	}
	return q.rt.QuotaAccess, nil
}

func (q lateQuota) ResolveKey(ctx context.Context, host, provider string, identity *string) (ports.QuotaKey, error) {
	a, err := q.access()
	if err != nil {
		return "", err
	}
	return a.ResolveKey(ctx, host, provider, identity)
}

func (q lateQuota) Snapshot(ctx context.Context, key ports.QuotaKey) (*ports.QuotaSnapshot, error) {
	a, err := q.access()
	if err != nil {
		return nil, err
	}
	return a.Snapshot(ctx, key)
}

func (q lateQuota) StoreSnapshot(ctx context.Context, key ports.QuotaKey, snapshot ports.QuotaSnapshot) error {
	a, err := q.access()
	if err != nil {
		return err
	}
	return a.StoreSnapshot(ctx, key, snapshot)
}

func (q lateQuota) RecordLimitHit(ctx context.Context, key ports.QuotaKey, hit ports.LimitHit) error {
	a, err := q.access()
	if err != nil {
		return err
	}
	return a.RecordLimitHit(ctx, key, hit)
}

func (q lateQuota) ClearLimit(ctx context.Context, key ports.QuotaKey) error {
	a, err := q.access()
	if err != nil {
		return err
	}
	return a.ClearLimit(ctx, key)
}

type lateLimits struct {
	store   *db.CoreStore
	run     *runnersWiring
	onPhone func(bot string) bool
}

func (l lateLimits) deps() (rq.ClearDeps, error) {
	if l.run == nil {
		return rq.ClearDeps{}, runnersUnwired("the runners wiring")
	}
	quotas, peers := l.run.quotaStore, l.run.peers
	switch {
	case quotas == nil:
		return rq.ClearDeps{}, runnersUnwired("the quota store")
	case peers.quotaPush == nil:
		return rq.ClearDeps{}, runnersUnwired("the limit-cleared push")
	case peers.judgeNoter == nil:
		return rq.ClearDeps{}, runnersUnwired("the judge clear note")
	}
	return rq.ClearDeps{DB: l.store, Quotas: quotas, Push: peers.quotaPush, Judge: peers.judgeNoter, Ids: peers.quotaIDs, OnPhone: l.onPhone}, nil
}

func (l lateLimits) bot(ctx context.Context, id ports.BotID) (db.Bot, error) {
	var bot *db.Bot
	err := l.store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	if err != nil {
		return db.Bot{}, err
	}
	if bot == nil {
		return db.Bot{}, ports.NewPortError(ports.PortNotFound, "bot "+id+" not found")
	}
	return *bot, nil
}

func (l lateLimits) TurnCloseClearLimit(ctx context.Context, id ports.BotID) error {
	d, err := l.deps()
	if err != nil {
		return err
	}
	bot, err := l.bot(ctx, id)
	if err != nil {
		return err
	}
	return rq.ClearLimitHitForBot(ctx, d, bot)
}

func (l lateLimits) ClearLimitHitOlderThan(ctx context.Context, bot db.Bot, success time.Time) (bool, error) {
	d, err := l.deps()
	if err != nil {
		return false, err
	}
	return rq.ClearLimitHitForBotIfOlderThan(ctx, d, bot, success)
}
