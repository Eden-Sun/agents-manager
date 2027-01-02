package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/botinput"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudechrome"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	botDescendsSQL = `WITH RECURSIVE owned(id) AS (
             SELECT id FROM bots WHERE id = ?
             UNION
             SELECT child.id FROM bots child JOIN owned parent ON child.parent_bot_id = parent.id
         )
         SELECT EXISTS(SELECT 1 FROM owned WHERE id = ?)`
	pinSQL = `UPDATE bots SET is_primary = 1,
           primary_position = CASE WHEN primary_position = 0
             THEN (SELECT COALESCE(MAX(primary_position), 0) + 1 FROM bots) ELSE primary_position END
         WHERE id = ? AND deleted_at IS NULL`
	unpinSQL              = "UPDATE bots SET is_primary = 0 WHERE id = ? AND deleted_at IS NULL"
	unprojectedPrimarySet = "primary_position = CASE WHEN primary_position = 0 THEN (SELECT COALESCE(MAX(primary_position), 0) + 1 FROM bots) ELSE primary_position END"
	unprojectedUpdateSQL  = "UPDATE bots SET %s WHERE id = ? AND deleted_at IS NULL"
	apiBotSessionSQL      = "SELECT EXISTS(SELECT 1 FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL)"
)

var fleetEnvAllowedKeys = []string{
	"CLAUDE_CODE_AUTO_COMPACT_WINDOW",
	"CLAUDE_CODE_MAX_OUTPUT_TOKENS",
	"CLAUDE_CODE_DISABLE_TERMINAL_TITLE",
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
}

var patchRoles = []string{"manager", "executor", "advisor", "specialist", "scheduler"}

func init() {
	write(http.MethodPatch, "/api/bots/{id}", patchBotRoute)
}

type patchBotIn struct {
	_               struct{}            `serde:"PatchBot"`
	Role            **string            `json:"role" serde:"default"`
	Model           **string            `json:"model" serde:"default"`
	Effort          **string            `json:"effort" serde:"default"`
	Fast            *bool               `json:"fast"`
	Persona         **string            `json:"persona" serde:"default"`
	Args            *[]string           `json:"args"`
	Autostart       *bool               `json:"autostart"`
	Name            *string             `json:"name"`
	InjectHooks     *bool               `json:"inject_hooks"`
	AutoApprove     *bool               `json:"auto_approve"`
	Primary         *bool               `json:"primary"`
	ManagerUse      *bool               `json:"manager_use"`
	Track           **string            `json:"track" serde:"default"`
	RuntimeOverride json.RawMessage     `json:"runtime_override" serde:"default"`
	Identity        **string            `json:"identity" serde:"default"`
	Env             *map[string]string  `json:"env"`
	EnvMerge        *map[string]*string `json:"env_merge"`
}

type botPatch struct {
	in             patchBotIn
	role, model    **string
	effortIn       **string
	persona, track **string
	identity       **string
	override       **runtimepolicy.RuntimeSettings
	overrideRaw    bool
	overrideValue  any
	env            *map[string]string
	effort         **string
	remapped       map[string]any
	chrome         *bool
	keepChrome     bool
}

func parseBotEnv(raw string) map[string]string {
	out := map[string]string{}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func fleetEnvForbiddenKeys(current, next map[string]string) []string {
	out := []string{}
	for _, k := range sortedKeys(next) {
		if cur, ok := current[k]; (!ok || cur != next[k]) && !slices.Contains(fleetEnvAllowedKeys, k) {
			out = append(out, k)
		}
	}
	return out
}

func mustBot(ctx context.Context, s *db.CoreStore, id string) (*db.Bot, error) {
	b, err := botByID(ctx, s, id)
	if err != nil {
		return nil, up(err)
	}
	if b == nil {
		return nil, notFound("bot")
	}
	return b, nil
}

func patchFleetAllowed(ctx context.Context, rt *Runtime, p auth.Principal, id string) (bool, error) {
	switch p.Kind {
	case auth.User:
		return true, nil
	case auth.Bot:
		target, err := botByID(ctx, rt.Store, id)
		if err != nil {
			return false, up(err)
		}
		if target == nil {
			return false, nil
		}
		return rt.Patching.FleetOperatorOver(ctx, p.BotID, *target)
	case auth.Service, auth.Child, auth.Unauthenticated:
	}
	return false, nil
}

func botDescendsFromOrIs(ctx context.Context, s *db.CoreStore, caller, target string) (bool, error) {
	var found int64
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, botDescendsSQL, caller, target)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&found)...)
		}
		return rows.Err()
	})
	if err != nil {
		return false, up(err)
	}
	return found != 0, nil
}

func unavailableRev(reason string, err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
		"reason": reason, "message": "configuration was not changed; retry PATCH: " + err.Error(),
		"retryable": true, "config_unchanged": true, "retry_after_secs": 5,
	}}
}

func (b *botPatch) beyondModel() bool {
	in := b.in
	return b.role != nil || b.persona != nil || b.track != nil || b.identity != nil || b.env != nil || b.overrideRaw ||
		in.EnvMerge != nil || in.Args != nil || in.Autostart != nil || in.Name != nil ||
		in.InjectHooks != nil || in.AutoApprove != nil || in.Primary != nil || in.ManagerUse != nil
}

func patchBotRoute(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Emit == nil || rt.Config == nil || rt.Patching == nil || rt.Creation == nil {
		return nil, notWired("bots")
	}
	var in patchBotIn
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}
	b := &botPatch{in: in, env: in.Env, role: in.Role, model: in.Model, effortIn: in.Effort, persona: in.Persona, track: in.Track, identity: in.Identity}
	if len(in.RuntimeOverride) > 0 {
		b.overrideRaw = true
		if string(in.RuntimeOverride) != "null" {
			v, err := decodeNumbers(in.RuntimeOverride)
			if err != nil {
				return nil, err
			}
			b.overrideValue = v
		}
	}
	return patchBot(ctx, rt, r.PathValue("id"), principalOf(ctx), b)
}

func patchBot(ctx context.Context, rt *Runtime, id string, p auth.Principal, b *botPatch) (map[string]any, error) {
	in := b.in
	isUser := p.Kind == auth.User
	if p.Kind == auth.Bot && b.beyondModel() {
		limited, err := rt.Patching.ModelOnlyPatch(ctx, p.BotID, id)
		if err != nil {
			return nil, up(err)
		}
		if limited {
			return nil, forbidden("user_only")
		}
	}
	if b.env != nil || in.EnvMerge != nil || b.overrideRaw {
		ok, err := patchFleetAllowed(ctx, rt, p, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, forbidden("user_only")
		}
	}
	if in.EnvMerge != nil {
		if b.env != nil {
			return nil, bad("env and env_merge are mutually exclusive")
		}
		cur, err := mustBot(ctx, rt.Store, id)
		if err != nil {
			return nil, err
		}
		env := parseBotEnv(cur.EnvJSON)
		for _, k := range sortedKeys(*in.EnvMerge) {
			if v := (*in.EnvMerge)[k]; v != nil {
				env[k] = *v
			} else {
				delete(env, k)
			}
		}
		b.env = &env
	}
	if !isUser && b.env != nil {
		cur, err := mustBot(ctx, rt.Store, id)
		if err != nil {
			return nil, err
		}
		if keys := fleetEnvForbiddenKeys(parseBotEnv(cur.EnvJSON), *b.env); len(keys) > 0 {
			return nil, &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "env_key_forbidden", "keys": keys}}
		}
	}
	if (b.identity != nil || b.role != nil || in.ManagerUse != nil || b.track != nil) && !isUser {
		return nil, forbidden("user_only")
	}
	if p.Kind == auth.Bot && (b.persona != nil || in.Args != nil || in.Autostart != nil || in.InjectHooks != nil || in.AutoApprove != nil || in.Primary != nil) {
		role, err := store.RoleOfBot(ctx, rt.Store, p.BotID)
		if err != nil {
			return nil, up(err)
		}
		if role == nil {
			return nil, forbidden("user_only")
		}
		owns, err := botDescendsFromOrIs(ctx, rt.Store, p.BotID, id)
		if err != nil {
			return nil, err
		}
		if !owns {
			return nil, forbidden("user_only")
		}
	}
	if in.Args != nil && !isUser {
		cur, err := mustBot(ctx, rt.Store, id)
		if err != nil {
			return nil, err
		}
		if !claudechrome.Unchanged(storedBotArgs(cur.ArgsJSON), *in.Args) {
			return nil, forbidden(chromeUserOnly)
		}
		b.keepChrome = true
	}
	if in.Args != nil && isUser && claudechrome.On(*in.Args) {
		if err := refuseSharedChrome(ctx, rt, id); err != nil {
			return nil, err
		}
	}
	if b.role != nil && *b.role != nil && !slices.Contains(patchRoles, **b.role) {
		return nil, bad("invalid role")
	}
	if b.role != nil || b.track != nil {
		cur, err := mustBot(ctx, rt.Store, id)
		if err != nil {
			return nil, err
		}
		nextRole, nextTrack := cur.Role, cur.Track
		if b.role != nil {
			nextRole = *b.role
		}
		if b.track != nil {
			nextTrack = *b.track
		}
		if nextRole != nil && *nextRole == "specialist" && (nextTrack == nil || strings.TrimSpace(*nextTrack) == "") {
			return nil, badValue(map[string]any{"error": "track_required"})
		}
		if b.role != nil && (*b.role == nil || **b.role != "specialist") && (cur.Track != nil || b.track != nil) {
			var cleared *string
			b.track = &cleared
		}
	}
	if b.env != nil {
		if err := checkEnvNames(*b.env); err != nil {
			return nil, err
		}
	}
	active, err := activeRun(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	if in.Name != nil {
		if !lcaux.ValidBotName(*in.Name) {
			return nil, bad("bot name: " + config.BotNameRule)
		}
		me, err := mustBot(ctx, rt.Store, id)
		if err != nil {
			return nil, err
		}
		all, err := liveBots(ctx, rt.Store)
		if err != nil {
			return nil, up(err)
		}
		for _, x := range all {
			if x.ID != id && x.ProjectID == me.ProjectID && x.Name == *in.Name {
				return nil, conflict("bot name already in use in this project", map[string]any{"name": *in.Name})
			}
		}
	}
	if b.model != nil && *b.model != nil {
		if e := botinput.CheckModel(**b.model); e != nil {
			return nil, e
		}
	}
	if b.model != nil {
		cur, err := mustBot(ctx, rt.Store, id)
		if err != nil {
			return nil, err
		}
		if *b.model != nil {
			if e := botinput.CheckMetaModel(cur.Kind, **b.model); e != nil {
				return nil, e
			}
		}
		if dm, _, ok := config.APIBotDefaults(cur.Kind); ok {
			m := dm
			if *b.model != nil {
				m = **b.model
			}
			m = strings.TrimSpace(m)
			if !config.APIBotModelSupportedFor(cur.Kind, m) {
				return nil, badValue(map[string]any{"error": "bad_request", "reason": "api_bot_model_unsupported"})
			}
			mp := &m
			b.model = &mp
		}
	}
	if b.model != nil || in.Fast != nil {
		cur, err := mustBot(ctx, rt.Store, id)
		if err != nil {
			return nil, err
		}
		if cur.Kind == kinds.ClaudeAPI {
			m := strOr(cur.Model)
			if b.model != nil {
				m = strOr(*b.model)
			}
			if m == "" {
				m = config.APIBotModel
			}
			fast := cur.Fast != 0
			if in.Fast != nil {
				fast = *in.Fast
			}
			if fast && !config.APIBotFastSupported(m) {
				return nil, badValue(map[string]any{"error": "bad_request", "reason": "api_bot_fast_unsupported_for_model"})
			}
		}
	}
	if b.env != nil {
		if e := botinput.CheckEnv(*b.env); e != nil {
			return nil, e
		}
	}
	if in.Args != nil {
		if e := botinput.CheckArgs(*in.Args); e != nil {
			return nil, e
		}
	}
	restartRelevant := b.role != nil || b.model != nil || b.effortIn != nil || in.Fast != nil || b.persona != nil || in.Args != nil ||
		b.identity != nil || b.env != nil || in.AutoApprove != nil || in.InjectHooks != nil || b.track != nil || b.overrideRaw || b.chrome != nil
	var prePatchRev *string
	if restartRelevant && active != nil {
		before, err := botByID(ctx, rt.Store, id)
		if err != nil {
			return nil, unavailableRev("launch_revision_baseline_unreadable", err)
		}
		if before == nil {
			return nil, notFound("bot")
		}
		rev := rt.Patching.LaunchRev(*before)
		prePatchRev = &rev
		if err := rt.Patching.StampLaunchRevIfMissing(ctx, *active, *before); err != nil {
			return nil, unavailableRev("launch_revision_baseline_failed", err)
		}
	}
	needsRestart := active != nil && restartRelevant
	cur, err := mustBot(ctx, rt.Store, id)
	if err != nil {
		return nil, err
	}
	kind := cur.Kind
	if b.model != nil {
		var m *string
		m, b.remapped = remapModel(kind, *b.model)
		b.model = &m
	}
	if b.effortIn != nil {
		e, err := config.NormalizeEffort(kind, strOr(*b.effortIn))
		if err != nil {
			return nil, bad(err.Error())
		}
		var ep *string
		if e != "" {
			ep = &e
		}
		b.effort = &ep
	}
	if (b.model != nil || b.effort != nil) && kind == kinds.OpenAIAPI {
		model := config.OpenAIAPIBotModel
		if cur.Model != nil {
			model = *cur.Model
		}
		if b.model != nil && *b.model != nil {
			model = **b.model
		}
		eff := cur.Effort
		if b.effort != nil {
			eff = *b.effort
		}
		if eff != nil && !config.OpenAIAPIEffortSupported(model, *eff) {
			return nil, badValue(map[string]any{"error": "bad_request", "reason": "api_bot_effort_unsupported_for_model"})
		}
	}
	if b.overrideRaw {
		var ro *runtimepolicy.RuntimeSettings
		if b.overrideValue != nil {
			model := strOr(cur.Model)
			if b.model != nil {
				model = strOr(*b.model)
			}
			s, e := runtimepolicy.ValidateBot(kind, model, b.overrideValue)
			if e != nil {
				return nil, e
			}
			ro = &s
		}
		b.override = &ro
	}
	release := func() {}
	if b.identity != nil && *b.identity != nil && strings.TrimSpace(**b.identity) != "" {
		host, err := botHost(ctx, rt.Store, id)
		if err != nil {
			return nil, up(err)
		}
		if rel, admitted := rt.Creation.AdmitIdentity(host, kind, *b.identity); admitted {
			release = rel
		}
		if _, err := checkIdentity(ctx, rt, host, *b.identity, kind); err != nil {
			release()
			return nil, err
		}
	}
	defer func() { release() }()
	modelNow := strOr(cur.Model)
	modelChanging := false
	if b.model != nil {
		if *b.model != nil {
			modelNow = **b.model
		} else {
			modelNow = ""
		}
		modelChanging = strings.TrimSpace(modelNow) != strings.TrimSpace(strOr(cur.Model))
	}
	identityNow := cur.Identity
	identityChanging := false
	if b.identity != nil {
		identityNow = *b.identity
		identityChanging = strings.TrimSpace(strOr(identityNow)) != strings.TrimSpace(strOr(cur.Identity))
	}
	if cur.Kind == muse.Kind && (modelChanging || identityChanging || in.Args != nil) {
		host, err := botHost(ctx, rt.Store, id)
		if err != nil {
			release()
			return nil, up(err)
		}
		if msg := musePlanBlockedMessage(rt, host, cur.Kind, identityNow, modelNow); msg != "" {
			release()
			return nil, bad(msg)
		}
		effectiveArgs := storedBotArgs(cur.ArgsJSON)
		if in.Args != nil {
			effectiveArgs = *in.Args
		}
		if msg := musePlanArgsRefusal(rt, host, cur.Kind, identityNow, modelNow, effectiveArgs); msg != "" {
			release()
			return nil, bad(msg)
		}
	}
	managedBy := cur.ManagedBy
	touchesConfig := restartRelevant || in.Name != nil || in.Autostart != nil || in.ManagerUse != nil
	if in.Primary != nil && touchesConfig && managedBy == "user" {
		return nil, bad("primary（只存 DB）不能跟會寫 config.toml 的欄位（name／autostart／model／effort／args／identity／env／manager_use…）同一個請求送，請分成兩次 PATCH")
	}
	if managedBy != "user" && b.role != nil && *b.role != nil && **b.role == "manager" {
		return nil, bad("child cannot be manager")
	}
	ctx, done, err := settle(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if managedBy == "user" && in.Primary != nil {
		stmt := unpinSQL
		if *in.Primary {
			stmt = pinSQL
		}
		n, err := execCount(ctx, rt.Store, stmt, id)
		if err != nil {
			return nil, up(err)
		}
		if n == 0 {
			return nil, notFound("bot")
		}
	}
	if !touchesConfig {
		if managedBy != "user" && in.Primary != nil {
			if err := patchUnprojectedBot(ctx, rt.Store, id, b); err != nil {
				return nil, err
			}
		}
		emitBotChanged(ctx, rt, id)
		return map[string]any{"needs_restart": false}, nil
	}
	if managedBy != "user" {
		if err := patchUnprojectedBot(ctx, rt.Store, id, b); err != nil {
			return nil, err
		}
	} else if err := rt.Config.PatchBot(ctx, id, b.configPatch()); err != nil {
		if errors.Is(err, ErrNoBot) {
			return nil, notFound("bot")
		}
		if errors.Is(err, ErrChromeUserOnly) {
			return nil, forbidden(chromeUserOnly)
		}
		return nil, projectionErr(err)
	}
	release()
	release = func() {}
	emitBotChanged(ctx, rt, id)
	if in.Name != nil {
		rt.Tasks.Go(context.WithoutCancel(ctx), "relabel bot tab", func(context.Context) { rt.Patching.RelabelTab(id) })
	}
	return finishPatch(ctx, rt, id, kind, b, needsRestart, prePatchRev)
}

func (b *botPatch) configPatch() BotPatch {
	in := b.in
	var identity **string
	if b.identity != nil {
		v := *b.identity
		if v != nil && strings.TrimSpace(*v) == "" {
			v = nil
		}
		identity = &v
	}
	var persona **string
	if b.persona != nil {
		v := *b.persona
		if v != nil && strings.TrimSpace(*v) == "" {
			v = nil
		}
		persona = &v
	}
	var track **string
	if b.track != nil {
		var v *string
		if *b.track != nil {
			if t := strings.TrimSpace(**b.track); t != "" {
				v = &t
			}
		}
		track = &v
	}
	return BotPatch{Role: b.role, Identity: identity, Env: b.env, Model: b.model, Effort: b.effort, Fast: in.Fast, Persona: persona,
		Args: in.Args, KeepChrome: b.keepChrome, ClaudeChrome: b.chrome, Autostart: in.Autostart, Name: in.Name, InjectHooks: in.InjectHooks, AutoApprove: in.AutoApprove,
		ManagerUse: in.ManagerUse, Track: track, RuntimeOverride: b.override}
}

func boolStr(v bool) *string {
	s := "0"
	if v {
		s = "1"
	}
	return &s
}

func patchUnprojectedBot(ctx context.Context, s *db.CoreStore, id string, b *botPatch) error {
	in := b.in
	var sets []string
	var vals []any
	push := func(col string, v *string) {
		sets = append(sets, col+" = ?")
		if v == nil {
			vals = append(vals, nil)
		} else {
			vals = append(vals, *v)
		}
	}
	cfg := b.configPatch()
	if b.role != nil {
		push("role", *b.role)
	}
	if cfg.Identity != nil {
		push("identity", *cfg.Identity)
	}
	if b.env != nil {
		j, err := serdejson.MarshalString(*b.env)
		if err != nil {
			j = "{}"
		}
		push("env_json", &j)
	}
	if b.model != nil {
		var m *string
		if *b.model != nil {
			if t := strings.TrimSpace(**b.model); t != "" {
				m = &t
			}
		}
		push("model", m)
	}
	if b.effort != nil {
		push("effort", *b.effort)
	}
	if in.Fast != nil {
		push("fast", boolStr(*in.Fast))
	}
	if cfg.Persona != nil {
		push("persona", *cfg.Persona)
	}
	if in.Args != nil {
		j, err := serdejson.MarshalString(*in.Args)
		if err != nil {
			j = "[]"
		}
		push("args_json", &j)
	}
	if in.Autostart != nil {
		push("autostart", boolStr(*in.Autostart))
	}
	if in.Name != nil {
		push("name", in.Name)
	}
	if in.InjectHooks != nil {
		push("inject_hooks", boolStr(*in.InjectHooks))
	}
	if in.AutoApprove != nil {
		push("auto_approve", boolStr(*in.AutoApprove))
	}
	if in.Primary != nil {
		if *in.Primary {
			sets = append(sets, "is_primary = 1", unprojectedPrimarySet)
		} else {
			sets = append(sets, "is_primary = 0")
		}
	}
	if in.ManagerUse != nil {
		push("manager_use", boolStr(*in.ManagerUse))
	}
	if cfg.Track != nil {
		push("track", *cfg.Track)
	}
	if b.override != nil {
		var j *string
		if *b.override != nil {
			v, err := serdejson.MarshalSortedString(**b.override)
			if err != nil {
				return up(err)
			}
			j = &v
		}
		push("runtime_override_json", j)
	}
	if len(sets) == 0 {
		return nil
	}
	n, err := execCount(ctx, s, fmt.Sprintf(unprojectedUpdateSQL, strings.Join(sets, ", ")), append(vals, id)...)
	if err != nil {
		return up(err)
	}
	if n == 0 {
		return notFound("bot")
	}
	return nil
}

func execCount(ctx context.Context, s *db.CoreStore, stmt string, args ...any) (int64, error) {
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func storedBotArgs(argsJSON string) []string {
	var args []string
	if err := serdejson.UnmarshalString(argsJSON, &args); err != nil {
		return nil
	}
	return args
}
