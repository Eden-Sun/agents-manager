package shellidentity

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/identityfence"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type CacheIdentities struct {
	Cache      *tools.Cache
	Auth       ports.HostAuthority
	Configured func(ctx context.Context) []tools.Identity
}

func (c CacheIdentities) Config(ctx context.Context) []tools.Identity { return c.Configured(ctx) }

func (c CacheIdentities) Shell(host string) ([]tools.Identity, bool) {
	return c.Cache.ShellIdentities(host)
}

func (c CacheIdentities) DropShell(ctx context.Context, fence ports.HostFence, host, kind, name string) bool {
	return c.Cache.DropShellIdentity(ctx, c.Auth, fence, host, kind, name)
}

var _ Identities = CacheIdentities{}

type ProcessFence struct{}

var _ IdentityFence = ProcessFence{}

func (ProcessFence) Exclusive(ctx context.Context, host, kind, identity string) (func(), error) {
	got := make(chan func(), 1)
	go func() { got <- identityfence.Exclusive(host, kind, identity) }()
	select {
	case release := <-got:
		return release, nil
	case <-ctx.Done():
		go func() { (<-got)() }()
		return nil, ctx.Err()
	}
}
