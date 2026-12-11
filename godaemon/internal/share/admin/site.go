package admin

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

type RemoteSite struct {
	Conn      *FencedConn
	Host      string
	Home      string
	Root      string
	Workspace string
	Outbox    string
}

func (r RemoteSite) LogValue() slog.Value {
	return slog.GroupValue(slog.String("host", r.Host), slog.String("workspace", r.Workspace), slog.String("outbox", r.Outbox))
}

type LocalSite struct {
	Workspace string
	Outbox    string
	HasOutbox bool
}

type ShareSite struct {
	Local  *LocalSite
	Remote *RemoteSite
}

var (
	ErrNotShareBot     = errors.New("not a share bot")
	ErrSiteUnavailable = errors.New("share site unavailable")
)

func RemoteSiteAt(conn *FencedConn, host, home, instance string, hasInstance bool, botID, workspace string) (*RemoteSite, bool) {
	rel := hosts.RemoteRootFor(instance, hasInstance)
	var root string
	if home == "/" {
		root = "/" + rel
	} else {
		root = strings.TrimRight(home, "/") + "/" + rel
	}
	outbox, ok := RemoteOutboxDir(home, instance, hasInstance, botID)
	if !ok {
		return nil, false
	}
	return &RemoteSite{Conn: conn, Host: host, Home: home, Root: root, Workspace: workspace, Outbox: outbox}, true
}

type SiteRow struct {
	Workspace string
	Host      string
}

type SiteEnv interface {
	ShareSiteRow(ctx context.Context, botID string, includeDeleted bool) (*SiteRow, error)
	HostConn(ctx context.Context, host string) (*FencedConn, bool)
	LocalOutbox(botID string) (string, bool)
	Instance() (string, bool)
	RemoteWired() error
}

func Resolve(ctx context.Context, env SiteEnv, botID string) (ShareSite, error) {
	return resolveInner(ctx, env, botID, false)
}

func ResolveIncludingDeleted(ctx context.Context, env SiteEnv, botID string) (ShareSite, error) {
	return resolveInner(ctx, env, botID, true)
}

func resolveInner(ctx context.Context, env SiteEnv, botID string, includeDeleted bool) (ShareSite, error) {
	if env == nil {
		return ShareSite{}, ErrSiteUnavailable
	}
	row, err := env.ShareSiteRow(ctx, botID, includeDeleted)
	if err != nil {
		slog.Warn("site::resolve DB query failed", "bot_id", botID, "error", err)
		return ShareSite{}, ErrSiteUnavailable
	}
	if row == nil {
		return ShareSite{}, ErrNotShareBot
	}
	if row.Host == hosts.LocalHost {
		ob, ok := env.LocalOutbox(botID)
		return ShareSite{Local: &LocalSite{Workspace: row.Workspace, Outbox: ob, HasOutbox: ok}}, nil
	}
	if err := env.RemoteWired(); err != nil {
		return ShareSite{}, err
	}
	conn, ok := env.HostConn(ctx, row.Host)
	if !ok || conn == nil || !conn.IsConnected() {
		return ShareSite{}, ErrSiteUnavailable
	}
	home, err := conn.Home(ctx)
	if err != nil {
		slog.Warn("site::resolve remote home failed", "host", row.Host, "error", err)
		return ShareSite{}, ErrSiteUnavailable
	}
	inst, hasInst := env.Instance()
	site, ok := RemoteSiteAt(conn, row.Host, home, inst, hasInst, botID, row.Workspace)
	if !ok {
		return ShareSite{}, ErrSiteUnavailable
	}
	return ShareSite{Remote: site}, nil
}
