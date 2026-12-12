package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func wireShareBudget(mode ports.Mode, env admin.SiteEnv) {
	if mode != ports.ModeLive || env == nil {
		sharecore.SetRemoteBudget(nil)
		return
	}
	sharecore.SetRemoteBudget(admin.RemoteBudget{Env: env})
}
