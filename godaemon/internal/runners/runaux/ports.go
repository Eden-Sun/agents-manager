package runaux

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	localHost      = "local"
	defaultAccount = "@default"
)

type HostTable interface {
	Fence(ctx context.Context, host string) (ports.HostFence, bool)
	IsCurrent(ctx context.Context, fence ports.HostFence) bool
	Names(ctx context.Context) []string
}

type IdentityRef struct {
	Kind string
	Env  map[string]string
}

type ToolLookup interface {
	CachedPath(ctx context.Context, host, kind string) (string, bool)
	Identity(ctx context.Context, host, name string) (IdentityRef, bool)
	HostHome(ctx context.Context, host string) (string, error)
}

type KindPrefs interface {
	KindDisabled(ctx context.Context, host, kind string) bool
	IdentityDisabled(ctx context.Context, host, kind, identity string) bool
}

type AgyPanePort interface {
	AgyModelsOnPane(ctx context.Context, host, exe string, home *string) ([]Model, error)
}

type ModelFiles interface {
	ports.LocalFS
	MkdirAll(ctx context.Context, path string) error
}
