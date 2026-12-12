package hostwire

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type HostChanges struct {
	Auth         *hostauth.Manager
	Conns        ConnStatus
	Tools        *tools.Cache
	Emit         func(ctx context.Context, kind string, payload any) error
	Herdr        func(host string, connected bool, cli *string) herdr.VersionSummary
	ToolsJSON    func(host string, t map[string]tools.ToolInfo) any
	Identities   func(host string, ids map[string]tools.IdentityInfo) any
	Shell        func(ids []tools.Identity) any
	Baseline     func(host string) (any, bool)
	ClaudeExpiry func(host string) (any, bool)
	DaemonStatus func(ctx context.Context)
	LiveBots     func(ctx context.Context, host string) ([]string, error)
	BotStatus    func(ctx context.Context, botID string)
}

func (h HostChanges) HostChanged(ctx context.Context, fence ports.HostFence) {
	h.Publish(ctx, fence)
}

func (h HostChanges) Publish(ctx context.Context, fence ports.HostFence) bool {
	ran, err := h.Auth.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		if err := h.Emit(ctx, "host_changed", h.View(fence.HostID)); err != nil {
			return err
		}
		h.dependents(ctx, fence.HostID)
		return nil
	})
	if err != nil {
		slog.Warn("host_changed not emitted", "host", fence.HostID, "error", err)
		return false
	}
	if !ran {
		slog.Debug("host_changed snapshot superseded; discarded", "host", fence.HostID)
	}
	return ran
}

func (h HostChanges) dependents(ctx context.Context, host string) {
	if h.DaemonStatus != nil {
		h.DaemonStatus(ctx)
	}
	if h.LiveBots == nil || h.BotStatus == nil {
		return
	}
	bots, err := h.LiveBots(ctx, host)
	if err != nil {
		slog.Warn("bot_status not emitted after host_changed: live bots unreadable", "host", host, "error", err)
		return
	}
	for _, id := range bots {
		h.BotStatus(ctx, id)
	}
}

func (h HostChanges) View(name string) map[string]any {
	st, _ := h.Conns.StatusOf(name)
	since := st.DisconnectedSince
	if name == hosts.LocalHost || st.Connected {
		since = ""
	}
	ev := map[string]any{
		"name":               name,
		"connected":          st.Connected,
		"error":              optString(st.Error),
		"disconnected_since": optString(since),
	}
	detected, ok := h.Tools.Snapshot(name)
	var cli *string
	if ok {
		cli = detected.HerdrCLI
	}
	if h.Herdr != nil {
		ev["herdr"] = h.Herdr(name, st.Connected, cli)
	} else {
		ev["herdr"] = herdr.Summary(nil, cli)
	}
	if ok {
		ev["tools"] = any(detected.Tools)
		if h.ToolsJSON != nil {
			ev["tools"] = h.ToolsJSON(name, detected.Tools)
		}
		ev["identities"] = any(detected.Identities)
		if h.Identities != nil {
			ev["identities"] = h.Identities(name, detected.Identities)
		}
		shell := detected.ShellIdentities
		if shell == nil {
			shell = []tools.Identity{}
		}
		ev["shell_identities"] = shell
		if h.Shell != nil {
			ev["shell_identities"] = h.Shell(shell)
		}
		ev["tools_checked_at"] = detected.CheckedAt
	}
	if h.Baseline != nil {
		if b, ok := h.Baseline(name); ok {
			ev["baseline"] = b
		}
	}
	if h.ClaudeExpiry != nil {
		if exp, ok := h.ClaudeExpiry(name); ok {
			ev["claude_login_expires_at"] = exp
		}
	}
	return ev
}

type IdentityRecheck struct {
	Deps        tools.Deps
	HostChanged func(ctx context.Context, fence ports.HostFence)
	LoggedIn    func(ctx context.Context, host, identity string, fence ports.HostFence)
	ClearPrompt func(host, identity string)
	Unpark      func(host, identity string, env map[string]string)
}

func (r IdentityRecheck) RecheckIdentityLogin(ctx context.Context, host, identity string, fence ports.HostFence) {
	r.Recheck(ctx, host, identity, fence)
}

func (r IdentityRecheck) Recheck(ctx context.Context, host, identity string, fence ports.HostFence) *bool {
	out := tools.RecheckIdentityLogin(ctx, r.Deps, host, identity, fence)
	if out.ClearPrompt && r.ClearPrompt != nil {
		r.ClearPrompt(host, identity)
	}
	if out.Changed {
		if r.HostChanged != nil {
			r.HostChanged(ctx, fence)
		}
		if out.NotifyLoggedIn && r.LoggedIn != nil {
			r.LoggedIn(ctx, host, identity, fence)
		}
	}
	if out.Unpark && r.Unpark != nil {
		r.Unpark(host, identity, out.UnparkEnv)
	}
	return out.LoggedIn
}
