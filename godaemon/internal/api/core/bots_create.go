package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/botinput"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudechrome"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	liveBotNamesSQL     = "SELECT name FROM bots WHERE project_id = ? AND deleted_at IS NULL"
	roleSetupMarkPrefix = "agm-role-setup:"
	profileRestricted   = "restricted"
	profileTrusted      = "trusted"
)

func init() {
	write(http.MethodPost, "/api/projects/{id}/bots", postBot)
}

type newBotIn struct {
	_               struct{}           `serde:"NewBot"`
	Name            string             `json:"name"`
	NameAuto        bool               `json:"name_auto" serde:"default"`
	Kind            string             `json:"kind"`
	Model           *string            `json:"model" serde:"default"`
	Effort          *string            `json:"effort" serde:"default"`
	Fast            bool               `json:"fast" serde:"default"`
	Persona         *string            `json:"persona" serde:"default"`
	Args            []string           `json:"args" serde:"default"`
	Autostart       bool               `json:"autostart" serde:"default"`
	InjectHooks     *bool              `json:"inject_hooks" serde:"default"`
	AutoApprove     *bool              `json:"auto_approve" serde:"default"`
	Identity        *string            `json:"identity" serde:"default"`
	Env             *map[string]string `json:"env" serde:"default"`
	ClientRequestID *string            `json:"client_request_id" serde:"default"`
	ShareProfile    *string            `json:"share_profile" serde:"default"`
	Role            *string            `json:"role" serde:"default"`
	ShareFolder     *ShareFolder       `json:"share_folder" serde:"default"`
	ConfirmTrusted  bool               `json:"confirm_trusted" serde:"default"`
}

func trimmedNonEmpty(s *string) (string, bool) {
	if s == nil {
		return "", false
	}
	t := strings.TrimSpace(*s)
	return t, t != ""
}

func checkAPIBotCreate(b *newBotIn, shareFolder *ShareFolder) error {
	badReason := func(reason string) error {
		return badValue(map[string]any{"error": "bad_request", "reason": reason})
	}
	model, hasModel := trimmedNonEmpty(b.Model)
	if hasModel && !config.APIBotModelSupportedFor(b.Kind, model) {
		return badReason("api_bot_model_unsupported")
	}
	if b.Kind == kinds.ClaudeAPI && b.Fast {
		m := config.APIBotModel
		if hasModel {
			m = model
		}
		if !config.APIBotFastSupported(m) {
			return badReason("api_bot_fast_unsupported_for_model")
		}
	}
	if b.Kind == kinds.OpenAIAPI {
		if b.Effort != nil {
			if e := strings.ToLower(strings.TrimSpace(*b.Effort)); e != "" {
				m := config.OpenAIAPIBotModel
				if hasModel {
					m = model
				}
				if !config.OpenAIAPIEffortSupported(m, e) {
					return badReason("api_bot_effort_unsupported_for_model")
				}
			}
		}
		if b.Fast {
			return badReason("api_bot_cli_fields_unsupported")
		}
	}
	_, hasIdentity := trimmedNonEmpty(b.Identity)
	_, hasProfile := trimmedNonEmpty(b.ShareProfile)
	if hasIdentity || len(b.Args) > 0 || (b.Env != nil && len(*b.Env) > 0) || hasProfile || shareFolder != nil || b.ConfirmTrusted || b.Autostart {
		return badReason("api_bot_cli_fields_unsupported")
	}
	return nil
}

func checkShareProfile(kind, host string, hostKnown bool) error {
	if kind != "claude" {
		return conflict("unsupported_kind", map[string]any{"kind": kind, "message": "分享用的受限 bot 目前只支援 claude（codex／grok 還沒有對應的籠子）"})
	}
	if host != localHost && !hostKnown {
		return conflict("unsupported_host", map[string]any{"host": host, "message": "找不到這台主機（請先在設定裡加上它）"})
	}
	return nil
}

func checkShareCreate(kind, host string, hostKnown bool, args []string, env *map[string]string) error {
	if err := checkShareProfile(kind, host, hostKnown); err != nil {
		return err
	}
	if len(args) > 0 || (env != nil && len(*env) > 0) {
		return badValue(map[string]any{"error": "bad_request", "reason": "restricted_no_custom", "message": "分享用的受限 bot 不吃自訂 args／env（啟動時一律由 daemon 決定）"})
	}
	return nil
}

func checkEnvNames(env map[string]string) error {
	for _, k := range sortedKeys(env) {
		if !tools.ValidEnvName(k) {
			return bad(fmt.Sprintf("env key `%s` is not a valid variable name (letters, digits and _ only, not starting with a digit)", k))
		}
	}
	return nil
}

func nextFreeName(wanted string, taken func(string) bool) string {
	base := wanted
	if i := strings.LastIndex(wanted, "-"); i >= 0 && i+1 < len(wanted) && strings.Trim(wanted[i+1:], "0123456789") == "" {
		base = wanted[:i]
	}
	for n := 1; ; n++ {
		suffix := fmt.Sprintf("-%d", n)
		room := 32 - utf8.RuneCountInString(suffix)
		if room < 0 {
			room = 0
		}
		runes := []rune(base)
		if len(runes) > room {
			runes = runes[:room]
		}
		candidate := string(runes) + suffix
		if candidate != wanted && !taken(candidate) {
			return candidate
		}
	}
}

func remapModel(kind string, model *string) (*string, map[string]any) {
	m, ok := trimmedNonEmpty(model)
	if !ok {
		return nil, nil
	}
	if to, remapped := runaux.RemapDeprecatedModel(kind, m); remapped {
		return &to, map[string]any{"model": map[string]any{"from": m, "to": to}}
	}
	return &m, nil
}

func liveBotNames(ctx context.Context, s *db.CoreStore, projectID string) ([]string, error) {
	var out []string
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, liveBotNamesSQL, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(db.StrictDests(&n)...); err != nil {
				return err
			}
			out = append(out, n)
		}
		return rows.Err()
	})
	return out, err
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func checkIdentity(ctx context.Context, rt *Runtime, host string, identity *string, kind string) (*string, error) {
	if identity == nil || strings.TrimSpace(*identity) == "" {
		return nil, nil
	}
	name := *identity
	k, found := rt.Creation.IdentityKind(ctx, host, name)
	if !found {
		return nil, notFound("identity")
	}
	if k != kind {
		return nil, bad(fmt.Sprintf("identity `%s` is for %s but this bot is %s", name, k, kind))
	}
	return &name, nil
}

func musePlanBlockedMessage(rt *Runtime, host, kind string, identity *string, model string) string {
	if kind != muse.Kind || rt.Quotas == nil || strings.TrimSpace(model) == "" {
		return ""
	}
	plan, ok := rt.Quotas.PlanForAccount(rt.Identities, host, kind, identity)
	if !ok || muse.PlanAllowsModel(plan, model) {
		return ""
	}
	return muse.PlanBlockedMessage(plan, model)
}

func musePlanArgsRefusal(rt *Runtime, host, kind string, identity *string, configured string, args []string) string {
	if kind != muse.Kind || rt.Quotas == nil {
		return ""
	}
	plan, ok := rt.Quotas.PlanForAccount(rt.Identities, host, kind, identity)
	if !ok {
		return ""
	}
	return muse.ArgsOverrideRefusal(plan, configured, args)
}

func postBot(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Emit == nil || rt.Config == nil || rt.Creation == nil {
		return nil, notWired("bots")
	}
	pid := r.PathValue("id")
	var b newBotIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	if principalOf(ctx).Kind != auth.User {
		env := map[string]string{}
		if b.Env != nil {
			env = *b.Env
		}
		if claudechrome.Mentions(b.Args, env) {
			return nil, forbidden(chromeUserOnly)
		}
	}
	return createBot(ctx, rt, pid, &b, b.ShareFolder, nil)
}

type memberSetup struct {
	role            string
	track, forkFrom *string
}

func createBot(ctx context.Context, rt *Runtime, pid string, b *newBotIn, shareFolder *ShareFolder, member *memberSetup) (map[string]any, error) {
	if !lcaux.ValidBotName(b.Name) {
		return nil, bad("bot name: " + config.BotNameRule)
	}
	if !config.ValidBotKind(b.Kind) {
		return nil, bad("kind must be " + config.BotKindsList())
	}
	project, err := projectByID(ctx, rt.Store, pid)
	if err != nil {
		return nil, up(err)
	}
	expert := project != nil && project.Mode == "expert"
	_, hasProfile := trimmedNonEmpty(b.ShareProfile)
	var role *string
	switch rv := strings.TrimSpace(strOr(b.Role)); {
	case b.Role == nil || rv == "":
		if expert && !hasProfile {
			r := "executor"
			role = &r
		}
	case rv == "scheduler":
		role = &rv
	case expert && (rv == "executor" || rv == "advisor"):
		role = &rv
	default:
		return nil, bad("role on create only accepts `scheduler` (expert projects also `executor`／`advisor`)")
	}
	var track, forkFrom *string
	if member != nil {
		role, forkFrom = &member.role, member.forkFrom
		if member.role == "specialist" {
			track = member.track
		}
	}
	apiBot := kinds.IsAPI(b.Kind)
	if apiBot {
		if err := checkAPIBotCreate(b, shareFolder); err != nil {
			return nil, err
		}
		if b.Kind == kinds.OpenAIAPI {
			if reason, ok := rt.Creation.OpenAIConfigured(ctx); !ok {
				return nil, conflict("openai_not_configured", map[string]any{"message": "OpenAI 未啟用或未設定金鑰", "detail": reason})
			}
		}
	}
	if b.Model != nil {
		if e := botinput.CheckModel(*b.Model); e != nil {
			return nil, e
		}
		if e := botinput.CheckMetaModel(b.Kind, *b.Model); e != nil {
			return nil, e
		}
	}
	if b.Env != nil {
		if e := botinput.CheckEnv(*b.Env); e != nil {
			return nil, e
		}
	}
	if e := botinput.CheckArgs(b.Args); e != nil {
		return nil, e
	}
	host := localHost
	if project != nil {
		host = project.Host
	}
	if rt.Creation.KindDisabled(ctx, host, b.Kind) {
		return nil, conflict("kind_disabled", map[string]any{"reason": "kind_disabled", "host": host, "kind": b.Kind})
	}
	identity, err := checkIdentity(ctx, rt, host, b.Identity, b.Kind)
	if err != nil {
		return nil, err
	}
	if msg := musePlanBlockedMessage(rt, host, b.Kind, identity, strOr(b.Model)); msg != "" {
		return nil, bad(msg)
	}
	if msg := musePlanArgsRefusal(rt, host, b.Kind, identity, strOr(b.Model), b.Args); msg != "" {
		return nil, bad(msg)
	}
	hostKnown := host == localHost || rt.Creation.HostKnown(ctx, host)
	var shareProfile *string
	if p, ok := trimmedNonEmpty(b.ShareProfile); ok {
		switch p {
		case profileRestricted:
			if err := checkShareCreate(b.Kind, host, hostKnown, b.Args, b.Env); err != nil {
				return nil, err
			}
		case profileTrusted:
			if !b.ConfirmTrusted {
				return nil, badValue(map[string]any{"error": "bad_request", "reason": "confirm_trusted_required",
					"message": "信任分享：拿到連結的人可以透過它操作這台機器上的任何東西，建立時要帶 confirm_trusted:true"})
			}
			if err := checkShareProfile(b.Kind, host, hostKnown); err != nil {
				return nil, err
			}
			if claudechrome.On(b.Args) {
				return nil, sharedChromeRefusal(map[string]any{})
			}
			if shareFolder != nil && shareFolder.Kind == "new" {
				return nil, bad("trusted share bots use an existing folder (share_folder.kind must be `existing`)")
			}
		default:
			return nil, bad(fmt.Sprintf("share_profile must be `restricted` or `trusted` (got `%s`)", p))
		}
		shareProfile = &p
	}
	if b.ConfirmTrusted && (shareProfile == nil || *shareProfile != profileTrusted) {
		return nil, bad("confirm_trusted is only for share_profile `trusted`")
	}
	restricted := shareProfile != nil && *shareProfile == profileRestricted
	shareBot := shareProfile != nil
	var model *string
	var remapped map[string]any
	if apiBot {
		m, ok := trimmedNonEmpty(b.Model)
		if !ok {
			m = config.APIBotModel
			if dm, _, has := config.APIBotDefaults(b.Kind); has {
				m = dm
			}
		}
		model = &m
	} else {
		model, remapped = remapModel(b.Kind, b.Model)
	}
	if b.Kind == kinds.MuseClaude && model == nil {
		m := muse.APIModelID
		model = &m
	}
	if restricted && model == nil {
		m := rt.Creation.LatestOpus(ctx, identity)
		model = &m
	}
	if shareFolder != nil && !shareBot {
		return nil, bad("share_folder is only for a share_profile")
	}
	var folder *ShareFolder
	if shareProfile != nil {
		switch {
		case shareFolder != nil:
			folder = shareFolder
		case *shareProfile == profileTrusted:
			if project == nil {
				return nil, notFound("project")
			}
			folder = &ShareFolder{Kind: "existing", Path: project.Path}
		default:
			folder = &ShareFolder{Kind: "new", Name: b.Name}
		}
	}
	effortStr, err := config.NormalizeEffort(b.Kind, strOr(b.Effort))
	if err != nil {
		return nil, bad(err.Error())
	}
	var effort *string
	if effortStr != "" {
		effort = &effortStr
	}
	if b.Kind == kinds.MuseClaude && effort == nil {
		e := "high"
		effort = &e
	}
	if apiBot && effort == nil {
		e := config.APIBotDefaultEffort
		if _, de, has := config.APIBotDefaults(b.Kind); has {
			e = de
		}
		effort = &e
	}
	env := map[string]string{}
	if b.Env != nil {
		env = *b.Env
	}
	if err := checkEnvNames(env); err != nil {
		return nil, err
	}
	args := b.Args
	if args == nil {
		args = []string{}
	}
	id := db.NewULID()
	var requestID *string
	if c, ok := trimmedNonEmpty(b.ClientRequestID); ok {
		if len(c) > 128 || strings.Trim(c, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.:") != "" {
			return nil, bad("client_request_id must be 1..=128 chars of [A-Za-z0-9-_.:]")
		}
		if strings.HasPrefix(c, roleSetupMarkPrefix) {
			return nil, bad(fmt.Sprintf("client_request_id must not start with `%s` (reserved)", roleSetupMarkPrefix))
		}
		requestID = &c
	}
	var persona *string
	if b.Persona != nil && strings.TrimSpace(*b.Persona) != "" {
		persona = b.Persona
	}
	injectHooks := b.InjectHooks == nil || *b.InjectHooks
	autoApprove := b.AutoApprove == nil || *b.AutoApprove
	var fingerprint *string
	if requestID != nil {
		var name any = b.Name
		if b.NameAuto {
			name = nil
		}
		var folderV any
		if folder != nil {
			folderV = folder.value()
		}
		fp, err := serdejson.MarshalString([]any{pid, name, b.NameAuto, b.Kind, strOrNil(model), strOrNil(effort), b.Fast, strOrNil(persona), args,
			b.Autostart, injectHooks, autoApprove, strOrNil(identity), env, restricted, folderV, strOrNil(shareProfile), strOrNil(role)})
		if err != nil {
			return nil, up(err)
		}
		fingerprint = &fp
	}
	dbNames, err := liveBotNames(ctx, rt.Store, pid)
	if err != nil {
		return nil, up(err)
	}
	var ws *ShareWorkspace
	if folder != nil {
		replay := requestID != nil && rt.Creation.RequestIDInConfig(ctx, *requestID)
		w, err := rt.Creation.ReserveShareBot(ctx, host, id, *shareProfile, *folder, replay)
		if err != nil {
			return nil, err
		}
		ws = &w
	}
	release, admitted := rt.Creation.AdmitIdentity(host, b.Kind, identity)
	if admitted {
		if _, err := checkIdentity(ctx, rt, host, identity, b.Kind); err != nil {
			release()
			if ws != nil {
				rt.Creation.FinishShareBot(ctx, host, id, *ws, false)
			}
			return nil, err
		}
	}
	usedName := b.Name
	spec := NewBotCfg{ID: id, Kind: b.Kind, Role: role, Track: track, ForkFrom: forkFrom, Model: model, Effort: effort, Fast: b.Fast, Persona: persona, Args: args,
		Autostart: b.Autostart, InjectHooks: injectHooks || shareBot, AutoApprove: autoApprove && !restricted, Identity: identity, Env: env,
		CreateRequestID: requestID, CreateFingerprint: fingerprint,
		PickName: func(inConfig func(string) bool) (string, error) {
			taken := func(n string) bool { return slices.Contains(dbNames, n) || inConfig(n) }
			name := b.Name
			if taken(b.Name) {
				if !b.NameAuto {
					return "", ErrDuplicateName
				}
				name = nextFreeName(b.Name, taken)
			}
			usedName = name
			return name, nil
		}}
	created, cerr := rt.Config.CreateBot(ctx, pid, spec)
	if admitted {
		release()
	}
	if ws != nil {
		done := cerr == nil && !created.Replayed
		rt.Creation.FinishShareBot(ctx, host, id, *ws, done)
		if done && host != localHost {
			rt.Creation.KeepNewRemoteShare(ctx, id)
		}
	}
	if cerr != nil {
		var reused *RequestIDReused
		switch {
		case errors.As(cerr, &reused):
			return nil, conflict("request_id_reused", map[string]any{"bot_id": reused.BotID, "detail": "same client_request_id, different request"})
		case errors.Is(cerr, ErrDuplicateName):
			return nil, conflict("bot name already in use", map[string]any{"name": b.Name})
		case errors.Is(cerr, ErrNoProject):
			return nil, notFound("project")
		case errors.Is(cerr, ErrUnknownIdentity):
			return nil, notFound("identity")
		}
		return nil, projectionErr(cerr)
	}
	if created.Replayed {
		out := map[string]any{"bot_id": created.BotID, "name": created.Name, "replayed": true}
		if remapped != nil {
			out["remapped"] = remapped
		}
		return out, nil
	}
	rt.Emit("bot_changed", map[string]any{"bot_id": id})
	out := map[string]any{"bot_id": id, "name": usedName}
	if remapped != nil {
		out["remapped"] = remapped
	}
	return out, nil
}

func strOr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
