package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostbaseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/loginprompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func wireHostBaseline(c *core, auth *hostauth.Manager, cache *tools.Cache, store *config.Store) (*hostbaseline.Service, error) {
	w := &c.hostSvc
	w.baselines = baseline.NewCache()
	w.agyErrors = quotaagy.NewProbeErrors()
	changed := func(ctx context.Context, fence ports.HostFence) { c.hosts.changes.HostChanged(ctx, fence) }
	svc, err := hostbaseline.New(hostbaseline.Deps{
		Auth: auth, Exec: c.rt.HostExec, Tools: cache, Store: store,
		Cache: w.baselines, Auto: hostbaseline.NewAuto(), Tasks: c.rt.BgTasks, NowRFC: db.Now,
		ToolsInstalled:  c.hostToolsInstalled,
		Disabled:        c.run.kindPrefs.KindDisabled,
		SpawnDetect:     func(host string) { c.hosts.conns.loops.Detect(host) },
		HostChanged:     hostEvents{c}.HostChanged,
		EmitHostChanged: changed,
		PushOpsAlert: func(ctx context.Context, key string, payload map[string]any) (bool, error) {
			_, pushed, err := supervisorinbox.PushOpsAlert(ctx, c.store, key, nil, payload)
			return pushed, err
		},
		ToolsJSON:      c.hostToolsJSON,
		IdentitiesJSON: c.hostIdentitiesJSON,
		MuseLoginRefresh: func(ctx context.Context, host string) {
			if m := c.hostSvc.muse; m != nil {
				if _, err := m.RefreshAfterLogin(ctx, host); err != nil {
					slog.Warn("muse quota refresh after login failed", "host", host, "error", err)
				}
			}
		},
	})
	w.baseline = svc
	return svc, err
}

func (c *core) hostToolsInstalled(host string) {
	ctx := c.lifetime()
	c.hostSvc.identityKinds.CleanupHost(ctx, host)
	c.sup.w.BackfillQuotaLimits(ctx, host)
	c.lcSend.send.Queue.BackfillOnce(ctx, host)
}

func (c *core) hostToolsJSON(host string, t map[string]tools.ToolInfo) any {
	return c.hostSvc.agyErrors.ToolsJSON(host, t)
}

type neededIdentity struct {
	tools.IdentityInfo
	LoginNeeded loginprompt.Needed `json:"login_needed"`
}

func (c *core) hostIdentitiesJSON(host string, ids map[string]tools.IdentityInfo) any {
	out := make(map[string]any, len(ids))
	for name, info := range ids {
		out[name] = info
		if n, ok := c.lcTurn.loginNeed.Get(host, name); ok {
			out[name] = neededIdentity{IdentityInfo: info, LoginNeeded: n}
		}
	}
	return out
}

func (c *core) hostChangeViews(h hostwire.HostChanges) hostwire.HostChanges {
	h.ToolsJSON = c.hostToolsJSON
	h.Identities = c.hostIdentitiesJSON
	h.Shell = func(ids []tools.Identity) any { return identitiesJSON(ids) }
	h.Baseline = c.hostSvc.baseline.View
	h.ClaudeExpiry = func(host string) (any, bool) {
		exp := c.hostSvc.expiry.Expiries(host)
		return exp, len(exp) > 0
	}
	return h
}
