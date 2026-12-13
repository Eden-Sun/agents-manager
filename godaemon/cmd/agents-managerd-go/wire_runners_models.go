package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

type lateAgyModels struct{ c *core }

func (a lateAgyModels) AgyModelsOnPane(ctx context.Context, host, exe string, home *string) ([]runaux.Model, error) {
	p := a.c.run.agyProbes
	if p == nil {
		return nil, runnersUnwired("the agy models pane")
	}
	return p.AgyModelsOnPane(ctx, host, exe, home)
}

func wireRunnersModels(c *core) {
	models := runaux.NewModels(runaux.ModelsDeps{
		MuseAPI: func(ctx context.Context) muse.APIConfig {
			if c.rt.ConfigReader == nil {
				return muse.APIConfig{}
			}
			snap, err := c.rt.ConfigReader.Snapshot(ctx)
			if err != nil {
				return muse.APIConfig{}
			}
			return muse.APIConfig{Enabled: snap.MuseAPI.Enabled, KeyFile: snap.MuseAPI.KeyFile, SmallModel: snap.MuseAPI.SmallModel}
		},
		Cache:   c.run.modelsCache,
		Files:   c.rt.LocalFS,
		Exec:    c.rt.HostExec,
		Spawn:   c.outbound.stdio,
		Hosts:   runaux.AuthorityHostTable{Auth: c.hosts.auth, Hosts: c.hosts.auth, Entries: c.hosts.auth},
		Tools:   c.runnerTools(),
		Prefs:   c.run.kindPrefs,
		Pane:    lateAgyModels{c},
		DataDir: c.dataRoot(),
	})
	ledger := runaux.NewLedger(c.lifetime(), c.rt.Clock, c.rt.BgTasks)
	c.run.models = models
	c.run.modelsRefresh = runaux.NewRefresher(ledger, models, c.run.kindPrefs, c.runnerTools())
}
