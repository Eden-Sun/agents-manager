package tools

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (d Deps) IdentityForHost(ctx context.Context, host, name string) (Identity, bool) {
	return d.identityForHostCached(ctx, host, name)
}

func (c *Cache) ToolPath(host, kind string) (string, bool) {
	p := cachedPath(c, host, kind)
	return p, p != ""
}

func (d Deps) RecordLoggedOut(ctx context.Context, host, name, reason string, fence ports.HostFence) bool {
	now := d.Now()
	return d.Cache.write(ctx, d.Auth, host, fence, func(ht *HostTools) bool {
		return RecordIdentityLoggedOut(ht, name, reason, now)
	})
}

func (d Deps) ClearLoggedOut(ctx context.Context, host, name, reason string, fence ports.HostFence) bool {
	now := d.Now()
	return d.Cache.write(ctx, d.Auth, host, fence, func(ht *HostTools) bool {
		return ClearIdentityLoggedOut(ht, name, reason, now)
	})
}
