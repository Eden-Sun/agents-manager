package main

import "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/limitmenu"

func (c *core) turboEnabled() bool { return false }

func (c *core) newLimitMenu() (*limitmenu.Presser, error) {
	return limitmenu.New(limitmenu.Deps{
		Store: c.store, Routes: surveyRoutes{c}, Enabled: c.turboEnabled,
		TryBotLock: func(bot string) (func(), bool) {
			g, ok := c.rt.BotLock.TryLockBot(bot)
			if !ok {
				return nil, false
			}
			return g.Unlock, true
		},
	})
}
