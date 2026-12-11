package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
)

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
}

func wireRunners(c *core) error {
	store := &intents.Store{Core: c.store, Inbox: intents.SupervisorInbox{}}
	c.run = runnersWiring{
		intents:     store,
		intentStore: runwire.IntentStore{Store: store},
		restartHold: runwire.RestartHold{Holds: c.holds},
		kindPrefs:   runwire.KindPrefs{Store: c.store},
		modelsCache: runaux.NewModelsCache(c.rt.Clock),
		promptCache: promptcache.New(c.rt.Clock),
		relayLocks:  relay.NewLocks(),
		spawnGate:   relay.NewGate(),
		quotaCache:  quota.SQLCache{DB: c.conn},
	}
	return nil
}
