package tools

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *Cache) ShellIdentities(host string) ([]Identity, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ht, ok := c.hosts[host]
	if !ok {
		return nil, false
	}
	return append([]Identity(nil), ht.ShellIdentities...), true
}

func (c *Cache) DropShellIdentity(ctx context.Context, auth ports.HostAuthority, fence ports.HostFence, host, kind, name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !authClaim(ctx, auth, fence) {
		return false
	}
	ht, ok := c.hosts[host]
	if !ok {
		return true
	}
	kept := make([]Identity, 0, len(ht.ShellIdentities))
	for _, i := range ht.ShellIdentities {
		if !(i.Name == name && i.Kind == kind) {
			kept = append(kept, i)
		}
	}
	ht.ShellIdentities = kept
	if info, ok := ht.Identities[name]; ok && info.Kind == kind && info.Source == SourceShell {
		delete(ht.Identities, name)
	}
	return true
}
