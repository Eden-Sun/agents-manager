//go:build !windows

package main

import "context"

func (c *core) syncLocalHerdrAfterBringUp(context.Context, string) {}

func (c *core) localHerdrBringUp() func(context.Context) {
	return nil
}

func (c *core) bringUpLocalHerdr(context.Context) string {
	return ""
}
