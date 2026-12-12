package miscreads

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const missRetrySecs = 30

type Models struct {
	Cache interface {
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
	q, ok := plainQuery(r)
	if !ok {
		return nil, errToRust
	}
	var kind string
	if err := axumjson.Query(r, axumjson.Need("kind", &kind)); err != nil {
		return nil, err
	}
	if kinds.IsAPI(kind) {
		list, ok := apiBotModels(kind)
		if !ok {
			return nil, errToRust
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
			return cached, nil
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
	return list, nil
}
