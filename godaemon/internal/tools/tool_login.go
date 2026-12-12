package tools

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *Cache) SetLoggedIn(ctx context.Context, auth ports.HostAuthority, fence ports.HostFence, host, kind string, loggedIn bool) bool {
	return c.write(ctx, auth, host, fence, func(ht *HostTools) bool {
		t, ok := ht.Tools[kind]
		if !ok || !t.Installed || (t.LoggedIn != nil && *t.LoggedIn == loggedIn) {
			return false
		}
		t.LoggedIn = &loggedIn
		ht.Tools[kind] = t
		return true
	})
}

func (d Deps) RecordIdentityLogin(ctx context.Context, host, name string, fence ports.HostFence, loggedIn *bool, account, plan *string) LoginChange {
	now := d.Now()
	var login LoginChange
	d.Cache.write(ctx, d.Auth, host, fence, func(ht *HostTools) bool {
		login = RecordIdentityLogin(ht, name, loggedIn, account, plan, now)
		return login.Changed
	})
	return login
}
