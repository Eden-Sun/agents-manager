package runwire

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/trust"
)

const hostToolsTimeout = 20 * time.Second

type HostIdentities struct {
	Files   ports.LocalFS
	Auth    Authority
	Cache   *tools.Cache
	Lookup  func(ctx context.Context, host, name string) (*ports.IdentityInfo, error)
	Detect  func(ctx context.Context, host string, fence ports.HostFence) error
	Recheck func(ctx context.Context, host, name string, fence ports.HostFence) *bool
}

var _ start.Identities = HostIdentities{}

func (i HostIdentities) LookupIdentity(ctx context.Context, host, name string) (*ports.IdentityInfo, error) {
	return i.Lookup(ctx, host, name)
}

func (i HostIdentities) ForHost(ctx context.Context, host, name string) *ports.IdentityInfo {
	info, err := i.Lookup(ctx, host, name)
	if err != nil {
		slog.Warn("identity unreadable", "host", host, "identity", name, "error", err)
		return nil
	}
	return info
}

func (i HostIdentities) EnsureHostToolsDetected(ctx context.Context, host string) error {
	if _, known := i.Cache.Snapshot(host); known {
		return nil
	}
	fence, err := i.Auth.CurrentFence(ctx, host)
	if err != nil {
		return err
	}
	if fence == nil {
		return fmt.Errorf("unknown host `%s`", host)
	}
	bounded, cancel := context.WithTimeout(ctx, hostToolsTimeout)
	defer cancel()
	err = i.Detect(bounded, host, *fence)
	if err == nil {
		return nil
	}
	if _, known := i.Cache.Snapshot(host); known {
		return nil
	}
	if bounded.Err() != nil && ctx.Err() == nil {
		return fmt.Errorf("主機 %s 工具與身份偵測逾時", host)
	}
	return err
}

func (i HostIdentities) CachedLoggedOut(_ context.Context, host, name string) bool {
	seen, ok := i.Cache.Snapshot(host)
	if !ok {
		return false
	}
	info, ok := seen.Identities[name]
	return ok && info.LoggedIn != nil && !*info.LoggedIn
}

func (i HostIdentities) RecheckLogin(ctx context.Context, host, name string) *bool {
	fence, err := i.Auth.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return nil
	}
	return i.Recheck(ctx, host, name, *fence)
}

func (HostIdentities) LocalHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

func (i HostIdentities) EnsureClaudeOnboarded(dir string) bool {
	return trust.EnsureClaudeOnboarded(context.Background(), i.Files, dir)
}
