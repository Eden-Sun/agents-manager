package hostwire

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type HostLink struct {
	Name      string
	Connected bool
}

func (s *Sessions) Links() ([]HostLink, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	names := s.Auth.Names()
	slices.SortFunc(names, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == hosts.LocalHost:
			return -1
		case b == hosts.LocalHost:
			return 1
		}
		return strings.Compare(a, b)
	})
	out := make([]HostLink, 0, len(names))
	for _, name := range names {
		st, ok := s.Conns.StatusOf(name)
		out = append(out, HostLink{Name: name, Connected: ok && st.Connected})
	}
	return out, nil
}

type Authority struct {
	*hostauth.Manager
	Conns ConnStatus
}

func (a Authority) ConnectedAt(fence ports.HostFence) bool {
	if a.Manager == nil || a.Conns == nil {
		return false
	}
	current, err := a.IsCurrent(context.Background(), fence)
	if err != nil || !current {
		return false
	}
	st, ok := a.Conns.StatusOf(fence.HostID)
	return ok && st.Connected
}

type PendingRestart struct {
	BotID   string
	BotName string
	Kind    string
	RunID   string
}

type HostPending struct {
	Host string
	PendingRestart
}

type GuardPending struct {
	mu       sync.Mutex
	hosts    map[string][]PendingRestart
	reported map[string]bool
}

func (g *GuardPending) Reported(host string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reported[host]
}

func (g *GuardPending) SetHost(host string, pending []PendingRestart) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reported == nil {
		g.reported = map[string]bool{}
	}
	g.reported[host] = true
	if len(pending) == 0 {
		delete(g.hosts, host)
		return
	}
	if g.hosts == nil {
		g.hosts = map[string][]PendingRestart{}
	}
	g.hosts[host] = slices.Clone(pending)
}

func (g *GuardPending) Snapshot() []HostPending {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []HostPending
	for host, list := range g.hosts {
		for _, p := range list {
			out = append(out, HostPending{Host: host, PendingRestart: p})
		}
	}
	slices.SortFunc(out, func(a, b HostPending) int {
		if c := strings.Compare(a.Host, b.Host); c != 0 {
			return c
		}
		return strings.Compare(a.BotID, b.BotID)
	})
	return out
}

type Identities struct {
	Config func() ([]tools.Identity, error)
	Tools  *tools.Cache
}

func (i Identities) IdentityForHost(ctx context.Context, host ports.HostID, name string) (*ports.IdentityInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if i.Config == nil || i.Tools == nil {
		return nil, ErrNotWired
	}
	cfg, err := i.Config()
	if err != nil {
		return nil, err
	}
	ht, known := i.Tools.Snapshot(host)
	id, ok := tools.IdentityForHost(tools.IdentitiesForHost(cfg, host, ht.ShellIdentities, known), name)
	if !ok {
		if strings.TrimSpace(name) != "agy" {
			return nil, nil
		}
		id = tools.Identity{Name: name, Kind: "agy"}
	}
	info := ports.IdentityInfo{Name: id.Name, Host: ports.HostID(strings.TrimSpace(id.Host)), Kind: id.Kind, Args: slices.Clone(id.Args)}
	if len(id.Env) > 0 {
		info.Env = maps.Clone(id.Env)
	}
	return &info, nil
}
