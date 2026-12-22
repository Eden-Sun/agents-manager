package cclass

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
)

type ConfigStore interface {
	Get() (config.Config, error)
	Fresh(ctx context.Context) (config.Config, error)
	Update(ctx context.Context, edit func(*config.Config) error) error
}

type ExternalSettings struct {
	Enabled   bool     `json:"enabled"`
	Available bool     `json:"available"`
	URLs      []string `json:"urls"`
}

type ExternalAccess interface {
	Lock(ctx context.Context) (unlock func(), err error)
	Settings(ctx context.Context) ExternalSettings
	AllowLAN() bool
	Enable(ctx context.Context) error
	Disable(ctx context.Context) error
}

type DueKind int

const (
	DueRestarted DueKind = iota + 1
	DueNotYet
	DueDropped
)

type DueOutcome struct {
	Kind   DueKind
	Reason string
}

type DueRestarter interface {
	RestartOneWhenDue(ctx context.Context, botID string) DueOutcome
}

type BulkDue struct {
	Bulk *reconcile.Bulk
}

func (b BulkDue) RestartOneWhenDue(ctx context.Context, botID string) DueOutcome {
	out := b.Bulk.RestartOneWhenDue(ctx, botID)
	switch {
	case out.Restarted():
		return DueOutcome{Kind: DueRestarted, Reason: out.Reason}
	case out.Dropped():
		return DueOutcome{Kind: DueDropped, Reason: out.Reason}
	}
	return DueOutcome{Kind: DueNotYet, Reason: out.Reason}
}

type Runtime struct {
	Store      *db.CoreStore
	Config     ConfigStore
	Projection ports.ConfigProjection
	Emit       func(kind string, payload map[string]any)
	External   ExternalAccess
	Turbo      turbo.Applier
	TurboSkip  func(ctx context.Context, names []string) []string
	Due        DueRestarter
	Shells     HostShells
	Stream     http.Handler
	ShellWake  func(host, paneID string)
	Login      LoginAssist
	ShellIDs   ShellIdentityDeleter
	Promoter   Promoter
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) bool
	Background context.Context
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) {
	current.Store(&rt)
}

func Reset() {
	current.Store(nil)
}

func (rt *Runtime) now() time.Time {
	if rt.Now != nil {
		return rt.Now()
	}
	return time.Now()
}

func (rt *Runtime) emit(kind string, payload map[string]any) {
	if rt.Emit != nil {
		rt.Emit(kind, payload)
	}
}

func (rt *Runtime) background() context.Context {
	if rt.Background != nil {
		return rt.Background
	}
	return context.Background()
}

func (rt *Runtime) sleep(ctx context.Context, d time.Duration) bool {
	if rt.Sleep != nil {
		return rt.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
