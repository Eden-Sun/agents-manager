package core

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type Views interface {
	StateJSON(ctx context.Context) (map[string]any, error)
	ViewForBot(ctx context.Context, botID string) (map[string]any, error)
	HostBaseline(ctx context.Context) (HostBaselineView, error)
}

type HostBaselineView struct {
	OrphanSyncKeys []string
	Sync           map[string]string
}

type Hosts interface {
	RemoteCanonicalDir(ctx context.Context, host, path string) (dir string, known bool, err error)
}

type Relocation struct {
	Old, New, Host, Label, Home string
	Intent                      string
	Release                     func()
}

type Relocator interface {
	Authorize(ctx context.Context, botID *string) error
	Prepare(ctx context.Context, projectID, rawPath string) (*Relocation, error)
	Begin(ctx context.Context, projectID string, r *Relocation) error
	RewriteDB(ctx context.Context, projectID string, r Relocation) error
	Abandon(ctx context.Context, r Relocation, why string)
}

type DeputyValidator interface {
	ValidateTarget(ctx context.Context, projectID string, expert bool, cfg relay.DeputyCfg) error
}

type ProjectHooks interface {
	DetectGitHub(ctx context.Context, projectID string)
	WithdrawDisabledSpecialists(ctx context.Context, projectID string)
	ReconcileHost(ctx context.Context, host string) error
}
