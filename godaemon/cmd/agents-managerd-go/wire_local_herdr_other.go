//go:build !windows

package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostcrud"
)

func (c *core) syncLocalHerdrAfterBringUp(context.Context, string) {}

func (c *core) localHerdrBringUp() func(context.Context) {
	return nil
}

func (c *core) bringUpLocalHerdr(context.Context) string {
	return ""
}

func (c *core) withLocalHerdrRecheck(e hostcrud.Env) hostcrud.Env {
	return e
}
