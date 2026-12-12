package runaux

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HostNameLister interface {
	Names() []string
}

type HostEntries interface {
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
}

type AuthorityHostTable struct {
	Auth    ports.HostAuthority
	Hosts   HostNameLister
	Entries HostEntries
}

func (t AuthorityHostTable) RemotePath(_ context.Context, fence ports.HostFence) (string, bool) {
	if t.Entries == nil {
		return "", false
	}
	entry, ok := t.Entries.Resolve(fence.HostID)
	if !ok || entry.Generation != fence.Generation {
		return "", false
	}
	return entry.Cfg.RemotePath, true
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
