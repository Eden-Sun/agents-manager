package runwire

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/clihooks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

var ErrNotPorted = errors.New("runwire：這段 Rust 行為 Go 尚未移植")

type SetupHosts struct{ B *Base }

var _ setup.Hosts = SetupHosts{}

func (h SetupHosts) Lookup(ctx context.Context, name string) (setup.Host, bool) {
	fence, err := h.B.fence(ctx, name)
	if err != nil || fence == nil {
		return setup.Host{}, false
	}
	out := setup.Host{Name: name, Fence: *fence}
	if name != LocalHost {
		entry, ok := h.B.Auth.Resolve(name)
		if !ok || entry.Generation != fence.Generation {
			return setup.Host{}, false
		}
		out.RemotePath = entry.Cfg.RemotePath
	}
	return out, true
}

func (h SetupHosts) Home(ctx context.Context, fence ports.HostFence) (string, error) {
	return h.B.Auth.Home(ctx, fence)
}

func (h SetupHosts) IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error) {
	return h.B.Auth.IsCurrent(ctx, fence)
}

func (h SetupHosts) DaemonURL(ctx context.Context, fence ports.HostFence, port uint16) (string, bool) {
	return h.B.Auth.DaemonURL(ctx, fence, port)
}

type SetupInbox struct{ B *Base }

var _ setup.Inbox = SetupInbox{}

func (i SetupInbox) PushOpsAlert(ctx context.Context, key, botID string, payload map[string]any) (bool, error) {
	var bot *string
	if botID != "" {
		bot = &botID
	}
	_, inserted, err := supervisorinbox.PushOpsAlert(ctx, i.B.Store, key, bot, payload)
	return inserted, err
}

type SetupShare struct{ B *Base }

var _ setup.Share = SetupShare{}

func (s SetupShare) CageSettings(settings map[string]any, workspace string, env map[string]string) {
	anyEnv := make(map[string]any, len(env))
	for k, v := range env {
		anyEnv[k] = v
	}
	admin.CageSettings(settings, workspace, anyEnv)
}

func (s SetupShare) WriteRemotePrivateFile(ctx context.Context, fence ports.HostFence, dir, name string, data []byte) error {
	if f := s.B.Peers.WriteRemotePrivateFile; f != nil {
		return f(ctx, fence, dir, name, data)
	}
	return ErrNotWired
}

type SetupModels struct{ B *Base }

var _ setup.ModelLister = SetupModels{}

func (m SetupModels) ModelsList(ctx context.Context, host, kind string) (map[string]any, error) {
	if f := m.B.Peers.ModelsList; f != nil {
		return f(ctx, host, kind)
	}
	return nil, ErrNotWired
}

type SetupCodexHooks struct{ B *Base }

var _ setup.CodexHooks = SetupCodexHooks{}

func (c SetupCodexHooks) LockHome(ctx context.Context, host, codexHome string) (func(), error) {
	return c.B.Codex().LockHome(ctx, host, codexHome)
}

func (c SetupCodexHooks) ObserveLocal(ctx context.Context, codexHome string) {
	c.B.Codex().ObserveLocal(ctx, codexHome)
}

func (c SetupCodexHooks) InstallLocal(ctx context.Context, codexHome string) (bool, error) {
	return c.B.Codex().InstallLocal(ctx, codexHome)
}

func (c SetupCodexHooks) ReconcileLocal(ctx context.Context, codexHome string, keepTrusted bool) error {
	return c.B.Codex().ReconcileLocal(ctx, codexHome, keepTrusted)
}

func (c SetupCodexHooks) ObserveRemote(ctx context.Context, fence ports.HostFence, codexHome, root string) {
	c.B.RemoteCodex(fence).Observe(ctx, codexHome, root)
}

func (c SetupCodexHooks) InstallRemote(ctx context.Context, fence ports.HostFence, codexHome, root string) (bool, error) {
	return c.B.RemoteCodex(fence).Install(ctx, codexHome, root)
}

func (c SetupCodexHooks) ReconcileRemote(ctx context.Context, fence ports.HostFence, codexHome, command string, keepTrusted bool) (bool, error) {
	return c.B.RemoteCodex(fence).Reconcile(ctx, codexHome, command, keepTrusted)
}

type SetupCLIHooks struct{ B *Base }

var _ setup.CLIHooks = SetupCLIHooks{}

func (c SetupCLIHooks) InstallLocalGrok(ctx context.Context, env map[string]string) error {
	_, err := c.B.Grok().InstallLocal(ctx, env, c.B.Home)
	return err
}

func (c SetupCLIHooks) InstallLocalAgy(ctx context.Context) error {
	if c.B.Home == "" {
		return errors.New("no home dir; cannot install the agy hooks")
	}
	_, err := c.B.Agy().InstallAt(ctx, c.B.Home)
	return err
}

func (c SetupCLIHooks) InstallRemoteAgy(ctx context.Context, fence ports.HostFence, home *string) (bool, error) {
	return c.B.RemoteAgy(fence).Install(ctx, home)
}

func (SetupCLIHooks) MergeRemoteGrok(existing *string, dispatcher, guard string) string {
	return clihooks.GrokHooksMergedRemote(existing, dispatcher, guard)
}
