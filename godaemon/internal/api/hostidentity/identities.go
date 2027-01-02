package hostidentity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/botinput"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudechrome"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projectrelocate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	slugNameRE = "[a-z][a-z0-9_-]{0,31}"

	PointDeleteAfterCheck racepoint.Point = "delete_identity_after_check"
)

var (
	identityNameRE = regexp.MustCompile(`^` + slugNameRE + `\z`)

	errDuplicate = errors.New("duplicate")
)

type newIdentity struct {
	_    struct{}          `serde:"NewIdentity"`
	Name string            `json:"name"`
	Kind string            `json:"kind"`
	Env  map[string]string `json:"env" serde:"default"`
	Args []string          `json:"args" serde:"default"`
	Host *string           `json:"host" serde:"default"`
}

func kindsList() string {
	k := tools.Kinds
	return strings.Join(k[:len(k)-1], ", ") + " or " + k[len(k)-1]
}

func checkIdentityEnvValues(env map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if strings.TrimSpace(env[k]) == "" {
			return bad(fmt.Sprintf("identity env `%s` value is empty (an empty value is the same as not setting it, so the identity would silently use the default account); give it a value or remove the entry", k))
		}
	}
	return nil
}

func checkAgyIdentity(env map[string]string) error {
	home, ok := tools.AgyIdentityHome(env)
	if !ok || home == "~" || home == "$HOME" || home == "${HOME}" {
		return bad("agy identity needs HOME=<directory> in env (e.g. HOME=$HOME/.agy-b); agy has no config-dir variable, so an identity is a separate HOME")
	}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if k != "HOME" {
			return bad(fmt.Sprintf("agy identity env only supports HOME (got `%s`)", k))
		}
	}
	return nil
}

func checkNewIdentity(b newIdentity) error {
	if err := botinput.CheckEnv(b.Env); err != nil {
		return err
	}
	if err := checkIdentityEnvValues(b.Env); err != nil {
		return err
	}
	if err := botinput.CheckArgs(b.Args); err != nil {
		return err
	}
	if !identityNameRE.MatchString(b.Name) {
		return bad("identity name must match " + slugNameRE)
	}
	if !slices.Contains(tools.Kinds, b.Kind) {
		return bad("kind must be " + kindsList())
	}
	if b.Name == tools.AgyDefaultIdentity {
		return ports.NewLcConflict("identity name is reserved", map[string]any{"name": b.Name, "message": "ag0 是內建的 agy 預設帳號，不能另建同名身份"})
	}
	if b.Kind == "agy" {
		return checkAgyIdentity(b.Env)
	}
	return nil
}

func (rt *Runtime) createIdentity(ctx context.Context, r *http.Request, p auth.Principal) (map[string]any, error) {
	if p.Kind == auth.Bot {
		role, err := store.RoleOfBot(ctx, rt.Store, p.BotID)
		if err != nil {
			return nil, upstream(err)
		}
		if role == nil {
			return nil, forbidden("user_only")
		}
	}
	var b newIdentity
	if err := axumjson.Body(r, &b); err != nil {
		return nil, err
	}
	if p.Kind != auth.User && claudechrome.Mentions(b.Args, b.Env) {
		return nil, forbidden("claude_chrome_user_only")
	}
	if err := checkNewIdentity(b); err != nil {
		return nil, err
	}
	host := ""
	if b.Host != nil {
		host = strings.TrimSpace(*b.Host)
	}
	if host != "" && host != tools.LocalHost && !slices.Contains(rt.Hosts.Names(), host) {
		return nil, ports.NewLcConflict("unknown host", map[string]any{"host": host})
	}
	next := config.IdentityCfg{Name: b.Name, Kind: b.Kind, Host: host, Env: b.Env, Args: b.Args}
	if next.Env == nil {
		next.Env = map[string]string{}
	}
	if next.Args == nil {
		next.Args = []string{}
	}
	ctx = context.WithoutCancel(ctx)
	err := rt.Projection.UpdateAndProject(ctx, func(cfg *config.Config) error {
		if slices.ContainsFunc(cfg.Identities, func(i config.IdentityCfg) bool {
			return i.Name == next.Name && i.HostOrLocal() == next.HostOrLocal()
		}) {
			return errDuplicate
		}
		cfg.Identities = append(cfg.Identities, next)
		return nil
	})
	if errors.Is(err, errDuplicate) {
		return nil, ports.NewLcConflict("identity name already in use", map[string]any{"name": b.Name})
	}
	if err != nil {
		return nil, projection.Err(err)
	}
	rt.ForgetModels(b.Name)
	if b.Kind == "agy" {
		rt.prepareAgyHome(ctx, next)
	}
	rt.Emit(ctx, "identities_changed", map[string]any{})
	for _, name := range rt.Hosts.Names() {
		rt.SpawnDetect(name)
	}
	return map[string]any{"name": b.Name}, nil
}

func (rt *Runtime) prepareAgyHome(ctx context.Context, i config.IdentityCfg) {
	host := i.HostOrLocal()
	fence, err := rt.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	home, err := rt.Hosts.Home(ctx, *fence)
	if err != nil {
		return
	}
	if err := tools.EnsureAgyShadowHome(ctx, rt.Exec, *fence, i.Env, home); err != nil {
		slog.Warn("agy shadow HOME could not be prepared", "host", host, "identity", i.Name, "error", err)
	}
}

func hostlessIdentityInEffect(cfg []config.IdentityCfg, host string, shell []config.IdentityCfg, name string) bool {
	for _, m := range tools.MergeIdentities(cfg, host, shell, true) {
		if m.Identity.Name == name {
			return m.Source == tools.SourceConfig && m.Identity.IsHostless()
		}
	}
	return false
}

func isUnknownIdentity(err error) bool {
	var invalid *configcheck.Invalid
	return errors.As(err, &invalid) && strings.Contains(invalid.Msg, "references unknown identity")
}

func (rt *Runtime) authorizeDelete(ctx context.Context, p auth.Principal, name, host string) error {
	if p.Kind == auth.User {
		return nil
	}
	if p.Kind != auth.Bot {
		return forbidden("user_only")
	}
	role, err := store.RoleOfBot(ctx, rt.Store, p.BotID)
	if err != nil {
		return upstream(err)
	}
	if role != nil {
		return nil
	}
	if err := (projectrelocate.Relocator{Store: rt.Store, FleetOperators: rt.FleetOperators}).Authorize(ctx, &p.BotID); err != nil {
		return err
	}
	slog.Info("fleet operator cross-project bot operation", "http", configcheck.HTTPCaller(ctx),
		"fleet_operator", p.BotID, "target_identity", name, "target_host", host, "op", "delete_identity")
	return nil
}

func (rt *Runtime) checkUnused(ctx context.Context, identities []config.IdentityCfg, name, host string, removingHostless bool) error {
	var bots []db.Bot
	if err := rt.Store.Read(func(q db.CoreConn) error {
		var err error
		bots, err = db.LiveBots(ctx, q)
		return err
	}); err != nil {
		return upstream(err)
	}
	for _, b := range bots {
		if b.Identity == nil || *b.Identity != name {
			continue
		}
		botHost := ""
		if err := rt.Store.Read(func(q db.CoreConn) error {
			var err error
			botHost, err = db.BotHost(ctx, q, b.ID)
			return err
		}); err != nil {
			return upstream(err)
		}
		shell, _ := rt.Tools.ShellIdentities(botHost)
		if botHost == host || (removingHostless && hostlessIdentityInEffect(identities, botHost, shell, name)) {
			return ports.NewLcConflict("identity still used by bots", map[string]any{"bot_id": b.ID, "host": botHost})
		}
	}
	return nil
}

func (rt *Runtime) deleteIdentity(ctx context.Context, r *http.Request, p auth.Principal) (map[string]any, error) {
	name := r.PathValue("name")
	var wanted string
	if err := axumjson.Query(r, axumjson.Default("host", &wanted)); err != nil {
		return nil, err
	}
	host := strings.TrimSpace(wanted)
	if host == "" {
		host = tools.LocalHost
	}
	if err := rt.authorizeDelete(ctx, p, name, host); err != nil {
		return nil, err
	}
	cfg, err := rt.Config.Get()
	if err != nil {
		return nil, upstream(err)
	}
	removingHostless := host == tools.LocalHost && slices.ContainsFunc(cfg.Identities, func(i config.IdentityCfg) bool {
		return i.Name == name && i.IsHostless()
	})
	if err := rt.checkUnused(ctx, cfg.Identities, name, host, removingHostless); err != nil {
		return nil, err
	}
	racepoint.Hit(ctx, PointDeleteAfterCheck, name)
	target := func(i config.IdentityCfg) bool { return i.Name == name && i.HostOrLocal() == host }
	removed := slices.IndexFunc(cfg.Identities, target)
	ctx = context.WithoutCancel(ctx)
	var after []config.IdentityCfg
	err = rt.Projection.UpdateAndProject(ctx, func(cfg *config.Config) error {
		after = slices.DeleteFunc(slices.Clone(cfg.Identities), target)
		cfg.Identities = after
		return nil
	})
	if isUnknownIdentity(err) {
		return nil, ports.NewLcConflict("identity still used by bots", map[string]any{"host": host, "detail": "a bot started using it while it was being deleted"})
	}
	if err != nil {
		return nil, projection.Err(err)
	}
	gone := rt.Tools.DropConfigIdentity(host, name, func(h string) bool {
		return h == host || (removingHostless && !slices.ContainsFunc(after, func(i config.IdentityCfg) bool {
			return i.Name == name && i.HostOrLocal() == h
		}))
	})
	if removed >= 0 {
		rt.forgetQuotas(ctx, cfg.Identities[removed].Kind, name, gone)
	}
	rt.ForgetModels(name)
	rt.Emit(ctx, "identities_changed", map[string]any{})
	return map[string]any{}, nil
}

func (rt *Runtime) forgetQuotas(ctx context.Context, kind, name string, hosts []string) {
	slices.Sort(hosts)
	for _, h := range slices.Compact(hosts) {
		key := quota.QuotaKey(h, quota.QuotaBase(kind, &name))
		_, existed := rt.Quotas.Get(key)
		rt.Quotas.Forget(key)
		if existed {
			rt.Emit(ctx, "quota_updated", map[string]any{"kind": key, "host": h, "quota": nil})
		}
	}
}
