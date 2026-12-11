package hostevents

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const sqlLiveBotsOnHost = `SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id
         WHERE b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.host = ? ORDER BY b.created_at`

type HostStatus struct {
	Name              string
	Connected         bool
	Error             *string
	DisconnectedSince *string
}

type Authority interface {
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
}

type ToolsView interface {
	Snapshot(host string) (tools.HostTools, bool)
}

type Deps struct {
	Auth             Authority
	Status           func(host string) HostStatus
	Hosts            func() []HostStatus
	LocalConnected   func() bool
	DefaultConnected func() bool
	Herdr            func(host string, connected bool, cli *string) any
	Tools            ToolsView
	ToolsJSON        func(host string, t map[string]tools.ToolInfo) any
	IdentitiesJSON   func(host string, ids map[string]tools.IdentityInfo) any
	Baseline         func(host string) (any, bool)
	LoginExpiry      func(host string) (any, bool)
	DB               db.CoreConn
	Emit             func(ctx context.Context, kind string, payload map[string]any)
	EmitBotStatus    func(ctx context.Context, botID string)
}

func (d Deps) HostsJSON() map[string]any {
	out := map[string]any{}
	for _, h := range d.Hosts() {
		out[h.Name] = map[string]any{"connected": h.Connected, "error": h.Error, "disconnected_since": h.DisconnectedSince}
	}
	return out
}

func (d Deps) EmitDaemonStatus(ctx context.Context) {
	d.Emit(ctx, eventbus.KindDaemonStatus, map[string]any{
		"herdr_connected":   d.LocalConnected(),
		"default_connected": d.DefaultConnected(),
		"hosts":             d.HostsJSON(),
	})
}

func (d Deps) HostChangedPayload(host string) map[string]any {
	st := d.Status(host)
	detected, ok := d.Tools.Snapshot(host)
	var cli *string
	if ok {
		cli = detected.HerdrCLI
	}
	ev := map[string]any{
		"name":               host,
		"connected":          st.Connected,
		"error":              st.Error,
		"disconnected_since": st.DisconnectedSince,
		"herdr":              d.Herdr(host, st.Connected, cli),
	}
	if ok {
		ev["tools"] = d.toolsJSON(host, detected.Tools)
		ev["identities"] = d.identitiesJSON(host, detected.Identities)
		ev["shell_identities"] = shellIdentitiesJSON(detected.ShellIdentities)
		ev["tools_checked_at"] = detected.CheckedAt
	}
	if d.Baseline != nil {
		if b, ok := d.Baseline(host); ok {
			ev["baseline"] = b
		}
	}
	if d.LoginExpiry != nil {
		if exp, ok := d.LoginExpiry(host); ok {
			ev["claude_login_expires_at"] = exp
		}
	}
	return ev
}

func (d Deps) toolsJSON(host string, t map[string]tools.ToolInfo) any {
	if d.ToolsJSON != nil {
		return d.ToolsJSON(host, t)
	}
	return t
}

func (d Deps) identitiesJSON(host string, ids map[string]tools.IdentityInfo) any {
	if d.IdentitiesJSON != nil {
		return d.IdentitiesJSON(host, ids)
	}
	return ids
}

func (d Deps) EmitHostChanged(ctx context.Context, fence ports.HostFence) bool {
	host := string(fence.HostID)
	published, err := d.Auth.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		d.Emit(ctx, eventbus.KindHostChanged, d.HostChangedPayload(host))
		d.EmitDaemonStatus(ctx)
		ids, err := d.liveBots(ctx, host)
		if err != nil {
			slog.Warn("host_changed: live bots on host unreadable", "host", host, "error", err)
		}
		for _, id := range ids {
			d.EmitBotStatus(ctx, id)
		}
		return nil
	})
	if err != nil || !published {
		slog.Debug("host_changed snapshot superseded; discarded", "host", host, "error", err)
		return false
	}
	return true
}

func (d Deps) liveBots(ctx context.Context, host string) ([]string, error) {
	rows, err := d.DB.QueryContext(ctx, sqlLiveBotsOnHost, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func shellIdentitiesJSON(ids []tools.Identity) []map[string]any {
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		env := id.Env
		if env == nil {
			env = map[string]string{}
		}
		args := id.Args
		if args == nil {
			args = []string{}
		}
		m := map[string]any{"name": id.Name, "kind": id.Kind, "env": env, "args": args}
		if id.Host != "" {
			m["host"] = id.Host
		}
		out = append(out, m)
	}
	return out
}
