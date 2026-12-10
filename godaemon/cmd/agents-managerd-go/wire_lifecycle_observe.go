package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/sessionpaused"
)

type lifecycleObserveWiring struct {
	unported       *observewire.Unported
	compacting     *compacting.Tracker
	paused         *sessionpaused.Tracker
	agyCompactions *statusline.Compactions
	screen         observed.Screen
}

func wireLifecycleObserve(c *core) error {
	c.rt.CaptureParser = observewire.NewCaptureParser(c.rt.Mode)
	c.lcObs = lifecycleObserveWiring{
		unported:       observewire.NewUnported(),
		compacting:     compacting.New(),
		paused:         sessionpaused.New(),
		agyCompactions: statusline.NewCompactions(),
		screen:         observewire.NewObservedScreen(c.rt.CaptureParser),
	}
	return nil
}
