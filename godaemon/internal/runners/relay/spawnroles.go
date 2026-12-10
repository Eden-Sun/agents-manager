package relay

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	ReasonChildCannotSpawn = "child_cannot_spawn"
	ReasonExpertNoChild    = "expert_no_child"
	sqlSpawnRoleBot        = "SELECT project_id, managed_by, parent_bot_id, deleted_at FROM bots WHERE id = ?"
	sqlSpawnRoleProject    = "SELECT mode, deleted_at FROM projects WHERE id = ?"
)

var ErrSpawnRolesNotReady = errors.New("spawn roles store is not bound")

type SpawnDenied struct {
	Reason  string
	Message string
}

func (e *SpawnDenied) Error() string {
	if e.Reason == "" {
		return "forbidden"
	}
	return "forbidden: " + e.Reason
}

type StoreRoles struct {
	Store *db.CoreStore
}

func (r StoreRoles) SpawnAuthority(ctx context.Context, botID string) error {
	if r.Store == nil {
		return ErrSpawnRolesNotReady
	}
	return r.Store.Read(func(q db.CoreConn) error {
		var (
			projectID, managedBy string
			parent, botDeleted   sql.NullString
		)
		found, err := scanOne(ctx, q, sqlSpawnRoleBot, []any{botID}, &projectID, &managedBy, &parent, &botDeleted)
		if err != nil {
			return err
		}
		if !found || botDeleted.Valid {
			return &SpawnDenied{}
		}
		var mode string
		var projectDeleted sql.NullString
		found, err = scanOne(ctx, q, sqlSpawnRoleProject, []any{projectID}, &mode, &projectDeleted)
		if err != nil {
			return err
		}
		switch {
		case !found || projectDeleted.Valid:
			return &SpawnDenied{}
		case parent.Valid || managedBy == "child":
			return &SpawnDenied{Reason: ReasonChildCannotSpawn}
		case mode == "expert":
			return &SpawnDenied{Reason: ReasonExpertNoChild, Message: ExpertNoChild}
		}
		return nil
	})
}
