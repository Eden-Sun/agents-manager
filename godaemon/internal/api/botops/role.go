package botops

import (
	"context"
	"errors"
	"strings"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const setRuntimeRolePolicySQL = "UPDATE runs SET runtime_role_policy=? WHERE id=?"

var errRoleNotWired = errors.New("api/core: Config, Patching or Creation")

type putBotRole struct {
	_     struct{} `serde:"PutBotRole"`
	Role  *string  `json:"role"`
	Track *string  `json:"track" serde:"default"`
}

func (*Runtime) roleGate() error {
	if !apicore.RolePatchWired() {
		return errRoleNotWired
	}
	return nil
}

func expertManagerOver(ctx context.Context, rt *Runtime, caller string, target *db.Bot) (bool, error) {
	ownChild := target.ManagedBy == "child" && target.ParentBotID != nil && *target.ParentBotID == caller
	if target.ID == caller || (target.ParentBotID != nil && !ownChild) || target.DeletedAt != nil {
		return false, nil
	}
	me, err := fetch[db.Bot](ctx, rt, caller)
	if err != nil || me == nil {
		return false, err
	}
	if me.DeletedAt != nil || me.ParentBotID != nil || me.Role == nil || *me.Role != "manager" || me.ProjectID != target.ProjectID {
		return false, nil
	}
	project, err := fetch[db.Project](ctx, rt, me.ProjectID)
	if err != nil {
		return false, err
	}
	return project != nil && project.DeletedAt == nil && project.Mode == "expert", nil
}

func managerRole(role *string) bool {
	return role == nil || *role == "executor" || *role == "advisor" || *role == "specialist"
}

func admitRole(ctx context.Context, rt *Runtime, q request, role, rawTrack, track *string) error {
	switch q.principal.Kind {
	case auth.User:
		return nil
	case auth.Bot:
	case auth.Service, auth.Child, auth.Unauthenticated:
		return forbidden("user_only")
	default:
		return forbidden("user_only")
	}
	target, err := botRow(ctx, rt, q.id)
	if err != nil {
		return err
	}
	manages, err := expertManagerOver(ctx, rt, q.principal.BotID, target)
	if err != nil {
		return err
	}
	specialist := role != nil && *role == "specialist"
	switch {
	case !manages || !managerRole(role):
		return forbidden("manager_role_scope")
	case !specialist && rawTrack != nil:
		return forbidden("user_only")
	case specialist && track == nil:
		return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "track_required"}}
	}
	return nil
}

func putRole(ctx context.Context, rt *Runtime, q request) (map[string]any, error) {
	var in putBotRole
	if err := apicore.DecodeBody(q.Request, &in); err != nil {
		return nil, err
	}
	role := in.Role
	if role != nil && strings.TrimSpace(*role) == "" {
		role = nil
	}
	var track *string
	if in.Track != nil {
		if t := strings.TrimSpace(*in.Track); t != "" {
			track = &t
		}
	}
	if err := admitRole(ctx, rt, q, role, in.Track, track); err != nil {
		return nil, err
	}
	patched, err := apicore.PatchBotRole(ctx, q.id, role, track)
	if err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	live, err := stampChildRole(ctx, rt, q.id)
	if err != nil {
		return nil, err
	}
	if !live {
		return patched, nil
	}
	rt.Emit("bot_changed", apicore.BotChangedPayload(ctx, q.id))
	return map[string]any{"needs_restart": false, "applied_live": true}, nil
}

func stampChildRole(ctx context.Context, rt *Runtime, id string) (bool, error) {
	bot, err := fetch[db.Bot](ctx, rt, id)
	if err != nil || bot == nil || bot.ManagedBy != "child" {
		return false, err
	}
	run, err := read(rt, func(q db.CoreConn) (*db.Run, error) { return db.ActiveRun(ctx, q, id) })
	if err != nil {
		return false, err
	}
	project, err := fetch[db.Project](ctx, rt, bot.ProjectID)
	if err != nil || run == nil || project == nil {
		return false, err
	}
	role := ""
	if bot.Role != nil {
		role = *bot.Role
	}
	policy := strings.Join([]string{project.ID, project.Host, project.Mode, role}, ":")
	if err := rt.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, setRuntimeRolePolicySQL, policy, run.ID)
		return err
	}); err != nil {
		return false, up(err)
	}
	return true, nil
}
