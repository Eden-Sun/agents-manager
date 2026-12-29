package miscreads

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const missRetrySecs = 30

type PlanReader interface {
	PlanForAccount(quota.Identities, string, string, *string) (string, bool)
}

type Models struct {
	Quotas     PlanReader
	Identities quota.Identities
	Cache      interface {
		Get(key string) (map[string]any, bool)
	}
	Lister interface {
		List(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error)
	}
	Refresher interface {
		OnCacheMiss(ctx context.Context, host, kind string, identity *string) map[string]any
	}
	Prefs interface {
		KindDisabled(ctx context.Context, host, kind string) bool
	}
	BotHost func(ctx context.Context, botID string) (string, error)
	HasRole func(ctx context.Context, botID string) (bool, error)
}

func kindsList() string {
	last := len(config.CLIKinds) - 1
	return strings.Join(config.CLIKinds[:last], ", ") + " or " + config.CLIKinds[last]
}

func principalBot(p auth.Principal) (id string, ok bool) {
	switch p.Kind {
	case auth.Bot:
		return p.BotID, true
	case auth.Child:
		return p.ChildID, true
	case auth.User, auth.Service:
	case auth.Unauthenticated:
	}
	return "", false
}

func (m *Models) hostOf(ctx context.Context, q map[string]string, who auth.Principal) (string, error) {
	if strings.TrimSpace(q["host"]) != "" {
		return q["host"], nil
	}
	if !flag(q["self_host"]) {
		return localHost, nil
	}
	bot, ok := principalBot(who)
	if !ok {
		return "", bad("self_host requires a bot principal")
	}
	host, err := m.BotHost(ctx, bot)
	if err != nil {
		return "", upstream(err)
	}
	return host, nil
}

func (m *Models) cacheOnly(ctx context.Context, who auth.Principal) (bool, error) {
	bot, ok := principalBot(who)
	if !ok || who.Kind == auth.Child {
		return ok, nil
	}
	role, err := m.HasRole(ctx, bot)
	if err != nil {
		return false, upstream(err)
	}
	return !role, nil
}

func listModels(rt *Runtime, r *http.Request) (any, error) {
	kind, err := modelsQuery(r)
	if err != nil {
		return nil, err
	}
	q := plainQuery(r)
	if kinds.IsAPI(kind) {
		list, ok := apiBotModels(kind)
		if !ok {
			return nil, upstream(errors.New("no static model list for kind " + kind))
		}
		return list, nil
	}
	if !slices.Contains(config.CLIKinds, kind) {
		return nil, bad("kind must be " + kindsList())
	}
	ctx, m := r.Context(), rt.Models
	who, _ := auth.FromContext(ctx)
	host, err := m.hostOf(ctx, q, who)
	if err != nil {
		return nil, err
	}
	if !rt.Known(ctx, host) {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	}
	if m.Prefs.KindDisabled(ctx, host, kind) {
		return nil, ports.NewLcConflict("kind_disabled", map[string]any{"host": host, "kind": kind})
	}
	var identity *string
	if name := q["identity"]; strings.TrimSpace(name) != "" && !tools.IsBuiltinDefaultIdentity(kind, name) {
		identity = &name
	}
	cacheOnly, err := m.cacheOnly(ctx, who)
	if err != nil {
		return nil, err
	}
	if cacheOnly {
		if cached, ok := m.Cache.Get(runaux.CacheKey(host, kind, identity)); ok {
			return m.decoratePlanBlocked(cached, host, kind, identity), nil
		}
		return nil, &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
			"error":            "model_cache_miss",
			"message":          "一般 Bot 只能讀取 10 分鐘內的模型快取；daemon 已排程背景刷新，請稍後重試（見 refresh）",
			"host":             host,
			"kind":             kind,
			"identity":         identity,
			"retry_after_secs": missRetrySecs,
			"refresh":          m.Refresher.OnCacheMiss(ctx, host, kind, identity),
		}}
	}
	list, err := m.Lister.List(ctx, host, kind, identity, flag(q["refresh"]))
	if err != nil {
		return nil, upstream(err)
	}
	return m.decoratePlanBlocked(list, host, kind, identity), nil
}

func (m *Models) decoratePlanBlocked(list map[string]any, host, kind string, identity *string) map[string]any {
	if kind != muse.Kind || m.Quotas == nil {
		return list
	}
	plan, ok := m.Quotas.PlanForAccount(m.Identities, host, kind, identity)
	if !ok || !muse.RestrictedPlan(plan) {
		return list
	}
	annotate := func(row map[string]any) map[string]any {
		id, _ := row["id"].(string)
		if muse.PlanAllowsModel(plan, id) {
			return row
		}
		cp := make(map[string]any, len(row)+1)
		for k, v := range row {
			cp[k] = v
		}
		cp["plan_blocked"] = plan
		return cp
	}
	out := make(map[string]any, len(list))
	for k, v := range list {
		out[k] = v
	}
	switch rows := list["models"].(type) {
	case []map[string]any:
		cp := make([]map[string]any, len(rows))
		for i, row := range rows {
			cp[i] = annotate(row)
		}
		out["models"] = cp
	case []any:
		cp := make([]any, len(rows))
		for i, row := range rows {
			if rm, ok := row.(map[string]any); ok {
				cp[i] = annotate(rm)
			} else {
				cp[i] = row
			}
		}
		out["models"] = cp
	}
	return out
}
