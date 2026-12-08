package runaux

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HostNameLister interface {
	Names() []string
}

type AuthorityHostTable struct {
	Auth  ports.HostAuthority
	Hosts HostNameLister
}

func (t AuthorityHostTable) Fence(ctx context.Context, host string) (ports.HostFence, bool) {
	fence, err := t.Auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return ports.HostFence{}, false
	}
	return *fence, true
}

func (t AuthorityHostTable) IsCurrent(ctx context.Context, fence ports.HostFence) bool {
	ok, err := t.Auth.IsCurrent(ctx, fence)
	return err == nil && ok
}

func (t AuthorityHostTable) Names(ctx context.Context) []string {
	if ctx.Err() != nil {
		return nil
	}
	return t.Hosts.Names()
}

var _ HostTable = AuthorityHostTable{}
var _ HostNamer = AuthorityHostTable{}
