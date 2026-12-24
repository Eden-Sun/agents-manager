package runwire

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type ToolsView interface {
	Snapshot(host string) (tools.HostTools, bool)
}

type HostHomes interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type Tools struct {
	View   ToolsView
	Config func() []tools.Identity
	Homes  HostHomes
}

var _ rq.KickTools = Tools{}
var _ runaux.ToolLookup = Tools{}

func (t Tools) identities(host string) []tools.Identity {
	cached, known := t.View.Snapshot(host)
	return tools.IdentitiesForHost(t.Config(), host, cached.ShellIdentities, known)
}

func (t Tools) CachedPath(_ context.Context, host, kind string) (string, bool) {
	cached, _ := t.View.Snapshot(host)
	info, ok := cached.Tools[kind]
	if !ok || info.Path == nil {
		return "", false
	}
	return *info.Path, true
}

func (t Tools) Identities(_ context.Context, host string) []qm.IdentityCfg {
	list := t.identities(host)
	out := make([]qm.IdentityCfg, len(list))
	for i, idn := range list {
		out[i] = qm.IdentityCfg{Name: idn.Name, Kind: idn.Kind, Env: idn.Env}
	}
	return out
}

func (t Tools) LoggedOut(host, identity string) bool {
	cached, _ := t.View.Snapshot(host)
	if info, ok := cached.Identities[identity]; ok {
		return info.LoggedIn != nil && !*info.LoggedIn
	}
	for _, idn := range t.identities(host) {
		if idn.Name == identity && qm.IdentitySharesDefault(idn.Kind, idn.Env) {
			tool := cached.Tools[idn.Kind]
			return tool.LoggedIn != nil && !*tool.LoggedIn
		}
	}
	return false
}

func (t Tools) Identity(_ context.Context, host, name string) (runaux.IdentityRef, bool) {
	idn, ok := tools.IdentityForHost(t.identities(host), name)
	if !ok {
		return runaux.IdentityRef{}, false
	}
	return runaux.IdentityRef{Kind: idn.Kind, Env: idn.Env}, true
}

func (t Tools) HostHome(ctx context.Context, host string) (string, error) {
	fence, err := t.Homes.Fence(ctx, host)
	if err != nil {
		return "", err
	}
	if fence == nil {
		return "", fmt.Errorf("host `%s` is not configured", host)
	}
	return t.Homes.Home(ctx, *fence)
}

func (t Tools) RelayIdentities(_ context.Context, host string) []relay.Identity {
	list := t.identities(host)
	out := make([]relay.Identity, len(list))
	for i, idn := range list {
		out[i] = relay.Identity{Name: idn.Name, Kind: idn.Kind}
	}
	return out
}

const (
	sqlKindDisabled     = "SELECT disabled FROM kind_prefs WHERE host=? AND kind=?"
	sqlIdentityDisabled = "SELECT disabled FROM identity_prefs WHERE host=? AND kind=? AND identity=?"
)

type KindPrefs struct {
	Store *db.CoreStore
}

var _ runaux.KindPrefs = KindPrefs{}

func (p KindPrefs) flag(ctx context.Context, stmt string, args ...any) bool {
	var disabled int64
	err := p.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&disabled)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return err == nil && disabled != 0
}

func (p KindPrefs) KindDisabled(ctx context.Context, host, kind string) bool {
	return p.flag(ctx, sqlKindDisabled, host, kind)
}

func (p KindPrefs) IdentityDisabled(ctx context.Context, host, kind, identity string) bool {
	return p.flag(ctx, sqlIdentityDisabled, host, kind, identity)
}
