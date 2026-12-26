package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	latestNativeSessionSQL = `SELECT native_session_id FROM runs
          WHERE bot_id = ? AND native_session_id IS NOT NULL
          ORDER BY (transcript_path IS NULL), started_at DESC, rowid DESC LIMIT 1`
	detachChildSQL   = "UPDATE bots SET managed_by='user', parent_bot_id=NULL WHERE id=?"
	adoptSessionSQL  = "UPDATE runs SET native_session_id=? WHERE id=(SELECT id FROM runs WHERE bot_id=? ORDER BY rowid DESC LIMIT 1)"
	adoptRoleMessage = "role must be executor, advisor, specialist or empty"

	configChangedOnDiskMessage = "config.toml changed on disk while it was being updated; nothing was written, retry the change"
)

func init() {
	write(http.MethodPost, "/api/projects/{id}/members", postMember)
	write(http.MethodPost, "/api/bots/{id}/member", postAdoptMember)
}

type hireMemberIn struct {
	_        struct{} `serde:"HireMember"`
	Name     string   `json:"name"`
	Kind     *string  `json:"kind" serde:"default"`
	Model    *string  `json:"model" serde:"default"`
	Effort   *string  `json:"effort" serde:"default"`
	Identity *string  `json:"identity" serde:"default"`
	Role     *string  `json:"role" serde:"default"`
	Track    *string  `json:"track" serde:"default"`
	ForkFrom *string  `json:"fork_from" serde:"default"`
}

type adoptMemberIn struct {
	_         struct{} `serde:"AdoptMember"`
	Role      *string  `json:"role"`
	Effort    *string  `json:"effort"`
	SessionID *string  `json:"session_id"`
	Track     *string  `json:"track"`
}

func liveBotByID(ctx context.Context, s *db.CoreStore, id string) (*db.Bot, error) {
	b, err := botByID(ctx, s, id)
	if err != nil {
		return nil, up(err)
	}
	if b == nil || b.DeletedAt != nil {
		return nil, nil
	}
	return b, nil
}

func mustLiveProject(ctx context.Context, s *db.CoreStore, id string) (*db.Project, error) {
	p, err := projectByID(ctx, s, id)
	if err != nil {
		return nil, up(err)
	}
	if p == nil || p.DeletedAt != nil {
		return nil, notFound("project")
	}
	return p, nil
}

func isProjectManager(ctx context.Context, s *db.CoreStore, caller, projectID string) (bool, error) {
	m, err := liveBotByID(ctx, s, caller)
	if err != nil || m == nil {
		return false, err
	}
	if m.ParentBotID != nil || m.ProjectID != projectID {
		return false, nil
	}
	if m.Role != nil && *m.Role == "manager" {
		return true, nil
	}
	p, err := projectByID(ctx, s, projectID)
	if err != nil {
		return false, up(err)
	}
	return p != nil && p.DeletedAt == nil && p.DeputyBotID != nil && *p.DeputyBotID == caller, nil
}

func forkKindRefusal(sourceKind, newKind string) string {
	switch {
	case sourceKind == newKind && (newKind == "codex" || newKind == "claude"):
		return ""
	case newKind == "codex":
		return "fork_source_not_codex"
	case sourceKind == "codex":
		return "fork_target_not_codex"
	case newKind == "claude":
		return "fork_source_not_claude"
	case sourceKind == "claude":
		return "fork_target_not_claude"
	}
	return "fork_kind_unsupported"
}

func validateForkSource(ctx context.Context, rt *Runtime, project *db.Project, sourceID, newKind string) error {
	refuse := func(reason string) error {
		return badValue(map[string]any{"error": "bad_request", "reason": reason, "fork_from": sourceID})
	}
	source, err := liveBotByID(ctx, rt.Store, sourceID)
	if err != nil {
		return err
	}
	if source == nil {
		return refuse("fork_source_not_found")
	}
	if source.ProjectID != project.ID {
		return refuse("fork_source_other_project")
	}
	host, err := botHost(ctx, rt.Store, source.ID)
	if err != nil {
		return up(err)
	}
	if host != project.Host {
		return refuse("fork_source_other_host")
	}
	if why := forkKindRefusal(source.Kind, newKind); why != "" {
		return refuse(why)
	}
	if source.Kind == "claude" {
		if rt.RefuseHandedOff == nil {
			return notWired("members")
		}
		if err := RefuseForkSource(ctx, source, rt.RefuseHandedOff); err != nil {
			return err
		}
	}
	session, found, err := queryOne(ctx, rt.Store, latestNativeSessionSQL, source.ID)
	if err != nil {
		return up(err)
	}
	if !found {
		return conflict("fork_source_no_session", map[string]any{"reason": "fork_source_no_session", "fork_from": sourceID})
	}
	if source.Kind != "claude" {
		return nil
	}
	transcript, _, err := queryOne(ctx, rt.Store, sourceTranscriptSQL, source.ID, session.String)
	if err != nil {
		return up(err)
	}
	return RefuseForkSession(ctx, rt.Store, source, session.String, &transcript.String)
}

func ownOrSource(own, from *string) *string {
	if v, ok := trimmedNonEmpty(own); ok {
		return &v
	}
	if _, ok := trimmedNonEmpty(from); ok {
		return from
	}
	return nil
}

func postMember(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Emit == nil || rt.Config == nil || rt.Creation == nil || rt.Patching == nil {
		return nil, notWired("members")
	}
	var b hireMemberIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	return hireMember(ctx, rt, r.PathValue("id"), principalOf(ctx), &b)
}

func hireMember(ctx context.Context, rt *Runtime, pid string, p auth.Principal, b *hireMemberIn) (map[string]any, error) {
	project, err := mustLiveProject(ctx, rt.Store, pid)
	if err != nil {
		return nil, err
	}
	allowed := false
	switch p.Kind {
	case auth.User:
		allowed = true
	case auth.Bot:
		if allowed, err = isProjectManager(ctx, rt.Store, p.BotID, pid); err != nil {
			return nil, err
		}
	case auth.Service, auth.Child, auth.Unauthenticated:
	}
	if !allowed || project.Mode != "expert" {
		return nil, forbidden("manager_role_scope")
	}
	role := "executor"
	switch rv := strings.TrimSpace(strOr(b.Role)); rv {
	case "", "executor":
	case "advisor", "specialist", "scheduler":
		role = rv
	default:
		return nil, bad("role must be executor, advisor, specialist or scheduler")
	}
	var track *string
	if t, ok := trimmedNonEmpty(b.Track); ok {
		track = &t
	}
	if role == "specialist" && track == nil {
		return nil, badValue(map[string]any{"error": "track_required"})
	}
	if b.ForkFrom != nil {
		if err := validateForkSource(ctx, rt, project, *b.ForkFrom, strOr(b.Kind)); err != nil {
			return nil, err
		}
	}
	if b.Kind == nil {
		return nil, bad("kind is required")
	}
	source := &db.Bot{}
	if b.ForkFrom != nil {
		s, err := botByID(ctx, rt.Store, *b.ForkFrom)
		if err != nil {
			return nil, up(err)
		}
		if s != nil {
			source = s
		}
	}
	ctx, done, err := settle(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	created, err := createBot(ctx, rt, pid, &newBotIn{Name: b.Name, Kind: *b.Kind, Model: ownOrSource(b.Model, source.Model),
		Effort: ownOrSource(b.Effort, source.Effort), Identity: ownOrSource(b.Identity, source.Identity)}, nil,
		&memberSetup{role: role, track: track, forkFrom: b.ForkFrom})
	if err != nil {
		return nil, err
	}
	id, ok := created["bot_id"].(string)
	if !ok {
		return created, nil
	}
	return map[string]any{"bot_id": id, "name": created["name"], "role": role}, nil
}

func postAdoptMember(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Emit == nil || rt.Config == nil {
		return nil, notWired("members")
	}
	var b adoptMemberIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	return adoptMember(ctx, rt, r.PathValue("id"), principalOf(ctx), &b)
}

func adoptRoleAllowed(role *string) bool {
	return role == nil || *role == "executor" || *role == "advisor" || *role == "specialist"
}

func checkAdoptPrincipal(ctx context.Context, rt *Runtime, p auth.Principal, projectID string, role *string) error {
	switch p.Kind {
	case auth.User:
		if !adoptRoleAllowed(role) {
			return bad(adoptRoleMessage)
		}
		return nil
	case auth.Bot:
		manager, err := isProjectManager(ctx, rt.Store, p.BotID, projectID)
		if err != nil {
			return err
		}
		if !manager || !adoptRoleAllowed(role) {
			return forbidden("manager_role_scope")
		}
		return nil
	case auth.Service, auth.Child, auth.Unauthenticated:
	}
	return forbidden("user_only")
}

func memberCfg(child *db.Bot, role, track, effort *string) config.BotCfg {
	var args []string
	if serdejson.UnmarshalString(child.ArgsJSON, &args) != nil {
		args = nil
	}
	var env map[string]string
	if serdejson.UnmarshalString(child.EnvJSON, &env) != nil {
		env = nil
	}
	id := child.ID
	return config.BotCfg{ID: &id, Name: child.Name, Kind: child.Kind, Role: role, Track: track, ManagerUse: true,
		Model: child.Model, Effort: effort, Fast: child.Fast != 0, Persona: child.Persona, Args: args, InjectHooks: true,
		AutoApprove: child.AutoApprove != 0, Identity: child.Identity, Env: env}
}

func adoptMember(ctx context.Context, rt *Runtime, id string, p auth.Principal, b *adoptMemberIn) (map[string]any, error) {
	lock, err := rt.Locks.LockBot(ctx, id)
	if err != nil {
		return nil, up(err)
	}
	defer lock.Unlock()
	child, err := liveBotByID(ctx, rt.Store, id)
	if err != nil {
		return nil, err
	}
	if child == nil {
		return nil, notFound("bot")
	}
	project, err := mustLiveProject(ctx, rt.Store, child.ProjectID)
	if err != nil {
		return nil, err
	}
	if child.ManagedBy != "child" || project.Mode != "expert" {
		return nil, conflict("only a child in an expert project becomes a member", map[string]any{"reason": "not_expert_child"})
	}
	var role, track *string
	if _, ok := trimmedNonEmpty(b.Role); ok {
		role = b.Role
	}
	if err := checkAdoptPrincipal(ctx, rt, p, child.ProjectID, role); err != nil {
		return nil, err
	}
	if role != nil && *role == "specialist" {
		t, ok := trimmedNonEmpty(b.Track)
		if !ok {
			return nil, badValue(map[string]any{"error": "track_required"})
		}
		track = &t
	}
	session, hasSession := trimmedNonEmpty(b.SessionID)
	if hasSession {
		if !validAdoptSession(child.Kind, session) {
			return nil, bad("`session_id` must be a plain session id for this bot's kind")
		}
		owned, err := sessionOwnedElsewhere(ctx, rt.Store, id, session)
		if err != nil {
			return nil, up(err)
		}
		if owned {
			return nil, conflict("session_owned_by_other_bot", map[string]any{"reason": "session_owned_by_other_bot"})
		}
	}
	if !lcaux.ValidBotName(child.Name) {
		return nil, bad("bot name: " + config.BotNameRule)
	}
	all, err := liveBots(ctx, rt.Store)
	if err != nil {
		return nil, up(err)
	}
	for _, x := range all {
		if x.ID != id && x.ProjectID == child.ProjectID && x.Name == child.Name && x.ManagedBy == "user" {
			return nil, conflict("a member with this name already exists in the project", map[string]any{"name": child.Name})
		}
	}
	effort := b.Effort
	if effort == nil {
		effort = child.Effort
	}
	var written []byte
	var undoer interface {
		AddBotEntryTracked(context.Context, string, config.BotCfg) ([]byte, error)
		RemoveBotEntryIfUnchanged(context.Context, string, string, []byte) error
	}
	added := false
	if rt.Config.BotEntryJSON(ctx, child.ProjectID, id) == nil {
		var ok bool
		undoer, ok = rt.Config.(interface {
			AddBotEntryTracked(context.Context, string, config.BotCfg) ([]byte, error)
			RemoveBotEntryIfUnchanged(context.Context, string, string, []byte) error
		})
		if !ok {
			return nil, conflict("config.toml was not changed", map[string]any{"reason": "member_config_failed", "message": "config rollback is not wired"})
		}
		written, err = undoer.AddBotEntryTracked(ctx, child.ProjectID, memberCfg(child, role, track, effort))
		if err != nil {
			return nil, conflict("config.toml was not changed", map[string]any{"reason": "member_config_failed", "message": memberConfigMessage(err)})
		}
		added = true
	}
	settled := context.WithoutCancel(ctx)
	if err := detachChild(settled, rt.Store, id, b.SessionID); err != nil {
		slog.Error("adopt member: detaching the child failed", "bot", id, "project", child.ProjectID, "error", err)
		if added {
			if rbErr := undoer.RemoveBotEntryIfUnchanged(settled, child.ProjectID, id, written); rbErr != nil {
				slog.Error("adopt member: rolling back the config entry failed too; a retry will skip the add and finish the detach", "bot", id, "project", child.ProjectID, "error", rbErr)
			}
		}
		return nil, up(err)
	}
	emitBotChanged(settled, rt, id)
	return map[string]any{"bot_id": id, "member": true, "needs_restart": true}, nil
}

func validAdoptSession(kind, session string) bool {
	if session == "" || strings.ContainsAny(session[:1], "-._") {
		return false
	}
	switch kinds.Harness(kind) {
	case "agy":
		return transcript.AgyValidSessionID(session)
	case "grok":
		return transcript.ValidSessionID(session)
	}
	return validPlainSession(session)
}

func sessionOwnedElsewhere(ctx context.Context, s *db.CoreStore, botID, session string) (bool, error) {
	var n int64
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT COUNT(*) FROM runs WHERE native_session_id = ? AND bot_id <> ?", session, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&n)
		}
		return rows.Err()
	})
	return n > 0, err
}

func memberConfigMessage(err error) string {
	if errors.Is(err, config.ErrConfigChangedOnDisk) {
		return configChangedOnDiskMessage
	}
	return err.Error()
}

func detachChild(ctx context.Context, s *db.CoreStore, id string, sessionID *string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, detachChildSQL, id); err != nil {
			return err
		}
		if session, ok := trimmedNonEmpty(sessionID); ok {
			if _, err := q.ExecContext(ctx, adoptSessionSQL, session, id); err != nil {
				return err
			}
		}
		return nil
	})
}
