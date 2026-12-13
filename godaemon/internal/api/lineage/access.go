package lineage

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const Group = "lineage"

const (
	supervisorID = "AGM"
	sqlActing    = "SELECT EXISTS(SELECT 1 FROM relay_requests r JOIN bots b ON b.id=r.to_bot_id JOIN projects p ON p.id=b.project_id WHERE r.to_bot_id=? AND p.deputy_bot_id=b.id AND p.mode='expert' AND p.deleted_at IS NULL AND r.redirected_from IS NOT NULL AND r.state IN ('pending','delivered'))"
)

type caller struct {
	id, managedBy string
	role          sql.NullString
	hasParent     bool
}

func forbidden(reason string) *apierr.Error {
	return &apierr.Error{Status: http.StatusForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func errRoleRequired() *apierr.Error {
	e := forbidden("role_required")
	e.Body["message"] = "session 血統只有管理者（母子模式為頂層 bot）、AGM 角色或使用者能改；其他成員與 child 只能讀"
	return e
}

func callerInProject(ctx context.Context, d *sql.DB, p auth.Principal, projectID string) (*caller, *apierr.Error) {
	switch p.Kind {
	case auth.User:
		return nil, nil
	case auth.Bot, auth.Child:
	case auth.Unauthenticated, auth.Service:
		return nil, forbidden("user_or_project_bot")
	}
	id, _ := p.CallerBot()
	c := caller{id: id}
	var own string
	var parent, deleted sql.NullString
	err := d.QueryRowContext(ctx, "SELECT project_id, managed_by, parent_bot_id, role, deleted_at FROM bots WHERE id = ?", id).
		Scan(db.StrictDests(&own, &c.managedBy, &parent, &c.role, &deleted)...)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deleted.Valid) {
		return nil, forbidden("unknown_bot")
	}
	if err != nil {
		return nil, apierr.Upstream(err)
	}
	if own != projectID {
		return nil, forbidden("cross_project")
	}
	c.hasParent = parent.Valid
	return &c, nil
}

func CheckReader(r *http.Request, d *sql.DB, projectID string) *apierr.Error {
	p, _ := auth.FromContext(r.Context())
	_, e := callerInProject(r.Context(), d, p, projectID)
	return e
}

func liveProject(ctx context.Context, d *sql.DB, projectID string) (mode string, e *apierr.Error) {
	var deleted sql.NullString
	err := d.QueryRowContext(ctx, "SELECT mode, deleted_at FROM projects WHERE id = ?", projectID).Scan(db.StrictDests(&mode, &deleted)...)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deleted.Valid) {
		return "", &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "what": "project"}}
	}
	if err != nil {
		return "", apierr.Upstream(err)
	}
	return mode, nil
}

func requireWriter(ctx context.Context, d *sql.DB, p auth.Principal, projectID string) (holder *string, e *apierr.Error) {
	bot, e := callerInProject(ctx, d, p, projectID)
	if e != nil || bot == nil {
		return nil, e
	}
	if p.Kind != auth.Bot || bot.hasParent {
		return nil, errRoleRequired()
	}
	mode, e := liveProject(ctx, d, projectID)
	if e != nil {
		return nil, e
	}
	expert := mode == "expert"
	if !expert && bot.managedBy != "child" {
		return &bot.id, nil
	}
	if expert && bot.role.String == "manager" {
		return &bot.id, nil
	}
	agm, err := hasAGMRole(ctx, d, bot.id)
	if err != nil {
		return nil, apierr.Upstream(err)
	}
	if agm {
		return &bot.id, nil
	}
	if (bot.role.String == "advisor" || bot.role.String == "specialist") && acting(ctx, d, bot.id) {
		return &bot.id, nil
	}
	return nil, errRoleRequired()
}

func hasAGMRole(ctx context.Context, d *sql.DB, botID string) (bool, error) {
	for _, q := range []struct{ stmt, key string }{
		{"SELECT bot_id FROM supervisors WHERE id = ?", supervisorID},
		{"SELECT bot_id FROM supervisor_roles WHERE role = ?", "responder"},
	} {
		var holder sql.NullString
		err := d.QueryRowContext(ctx, q.stmt, q.key).Scan(db.StrictDests(&holder)...)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if holder.Valid && holder.String == botID {
			return true, nil
		}
	}
	return false, nil
}

func acting(ctx context.Context, d *sql.DB, botID string) bool {
	var ok bool
	err := d.QueryRowContext(ctx, sqlActing, botID).Scan(db.StrictDests(&ok)...)
	return err == nil && ok
}
