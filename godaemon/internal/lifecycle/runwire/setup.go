package runwire

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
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

func (c SetupCodexHooks) inner() setup.CodexHooks {
	if c.B.Peers.CodexHooks == nil {
		return nil
	}
	return c.B.Peers.CodexHooks()
}

func (c SetupCodexHooks) LockHome(ctx context.Context, host, codexHome string) (func(), error) {
	if in := c.inner(); in != nil {
		return in.LockHome(ctx, host, codexHome)
	}
	return c.local().LockHome(ctx, host, codexHome)
}

func (c SetupCodexHooks) ObserveLocal(ctx context.Context, codexHome string) {
	if in := c.inner(); in != nil {
		in.ObserveLocal(ctx, codexHome)
		return
	}
	c.local().ObserveLocal(ctx, codexHome)
}

func (c SetupCodexHooks) InstallLocal(ctx context.Context, codexHome string) (bool, error) {
	if in := c.inner(); in != nil {
		return in.InstallLocal(ctx, codexHome)
	}
	return c.local().InstallLocal(ctx, codexHome)
}

func (c SetupCodexHooks) ReconcileLocal(ctx context.Context, codexHome string, keepTrusted bool) error {
	if in := c.inner(); in != nil {
		return in.ReconcileLocal(ctx, codexHome, keepTrusted)
	}
	return c.local().ReconcileLocal(ctx, codexHome, keepTrusted)
}

func (c SetupCodexHooks) ObserveRemote(ctx context.Context, fence ports.HostFence, codexHome, root string) {
	if in := c.inner(); in != nil {
		in.ObserveRemote(ctx, fence, codexHome, root)
	}
}

func (c SetupCodexHooks) InstallRemote(ctx context.Context, fence ports.HostFence, codexHome, root string) (bool, error) {
	if in := c.inner(); in != nil {
		return in.InstallRemote(ctx, fence, codexHome, root)
	}
	return false, ErrNotPorted
}

func (c SetupCodexHooks) ReconcileRemote(ctx context.Context, fence ports.HostFence, codexHome, command string, keepTrusted bool) (bool, error) {
	if in := c.inner(); in != nil {
		return in.ReconcileRemote(ctx, fence, codexHome, command, keepTrusted)
	}
	return false, ErrNotPorted
}

func (c SetupCodexHooks) local() clihooks.Codex { return c.B.Codex() }

type SetupCLIHooks struct{ B *Base }

var _ setup.CLIHooks = SetupCLIHooks{}

func (c SetupCLIHooks) inner() setup.CLIHooks {
	if c.B.Peers.CLIHooks == nil {
		return nil
	}
	return c.B.Peers.CLIHooks()
}

func (c SetupCLIHooks) InstallLocalGrok(ctx context.Context, env map[string]string) error {
	if in := c.inner(); in != nil {
		return in.InstallLocalGrok(ctx, env)
	}
	_, err := c.B.Grok().InstallLocal(ctx, env, c.B.Home)
	return err
}

func (c SetupCLIHooks) InstallLocalAgy(ctx context.Context) error {
	if in := c.inner(); in != nil {
		return in.InstallLocalAgy(ctx)
	}
	if c.B.Home == "" {
		return errors.New("no home dir; cannot install the agy hooks")
	}
	_, err := c.B.Agy().InstallAt(ctx, c.B.Home)
	return err
}

func (c SetupCLIHooks) InstallRemoteAgy(ctx context.Context, fence ports.HostFence, home *string) error {
	if in := c.inner(); in != nil {
		return in.InstallRemoteAgy(ctx, fence, home)
	}
	return ErrNotPorted
}

func (c SetupCLIHooks) MergeRemoteGrok(existing *string, dispatcher, guard string) string {
	if in := c.inner(); in != nil {
		return in.MergeRemoteGrok(existing, dispatcher, guard)
	}
	return clihooks.GrokHooksMergedRemote(existing, dispatcher, guard)
}

type SetupRemoteGuard struct{ B *Base }

var _ setup.RemoteGuard = SetupRemoteGuard{}

func (g SetupRemoteGuard) inner() setup.RemoteGuard {
	if g.B.Peers.RemoteGuard == nil {
		return nil
	}
	return g.B.Peers.RemoteGuard()
}

func (g SetupRemoteGuard) Script() string {
	if in := g.inner(); in != nil {
		return in.Script()
	}
	return "#!/bin/sh\necho 'agents-manager: kill guard is not ported to the Go daemon yet; refusing' >&2\nexit 2\n"
}

func (g SetupRemoteGuard) Signature(bot db.Bot, paths setup.RemoteHookPaths, timeZone string) (string, string, bool) {
	if in := g.inner(); in != nil {
		return in.Signature(bot, paths, timeZone)
	}
	return "", "", false
}

func (g SetupRemoteGuard) NoteStarted(ctx context.Context, fence ports.HostFence, paths setup.RemoteHookPaths, bot db.Bot, timeZone string) {
	if in := g.inner(); in != nil {
		in.NoteStarted(ctx, fence, paths, bot, timeZone)
	}
}
