package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

type runnerSpawn struct{ c *core }

var _ ports.StdioSpawner = runnerSpawn{}

func (s runnerSpawn) PortMode() ports.Mode { return s.c.rt.Mode }

func (s runnerSpawn) Spawn(ctx context.Context, spec ports.StdioSpec) (ports.StdioProcess, error) {
	if s.c.rt.Mode != ports.ModeLive {
		return nil, s.c.deny.refuse("codex app-server")
	}
	return hostexec.Stdio{}.Spawn(ctx, spec)
}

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
		Cache:   c.run.modelsCache,
		Files:   c.rt.LocalFS,
		Exec:    c.rt.HostExec,
		Spawn:   runnerSpawn{c},
		Hosts:   runaux.AuthorityHostTable{Auth: c.hosts.auth, Hosts: c.hosts.auth, Entries: c.hosts.auth},
		Tools:   c.runnerTools(),
		Prefs:   c.run.kindPrefs,
		Pane:    lateAgyModels{c},
		DataDir: c.shadowRoot,
	})
	ledger := runaux.NewLedger(c.lifetime(), c.rt.Clock, c.rt.BgTasks)
	c.run.models = models
	c.run.modelsRefresh = runaux.NewRefresher(ledger, models, c.run.kindPrefs, c.runnerTools())
}
