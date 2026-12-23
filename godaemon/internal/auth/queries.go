package auth

import (
	"database/sql"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const supervisorID = "AGM"

type botRow struct {
	id         string
	name       string
	projectID  string
	managedBy  string
	parent     sql.NullString
	deleted    sql.NullString
	role       sql.NullString
	managerUse int64
	hookToken  string
}

type projectRow struct {
	id          string
	mode        string
	deleted     sql.NullString
	deputyBotID sql.NullString
}

type requestMemo struct {
	bots  map[string]memoBot
	roles map[string]string
}

type memoBot struct {
	row   botRow
	found bool
}

func (rv Resolver) perRequest() Resolver {
	if rv.memo == nil {
		rv.memo = &requestMemo{bots: map[string]memoBot{}, roles: map[string]string{}}
	}
	return rv
}

func (rv Resolver) bot(id string) (botRow, bool, error) {
	if rv.memo == nil {
		return rv.readBot(id)
	}
	if m, ok := rv.memo.bots[id]; ok {
		return m.row, m.found, nil
	}
	b, found, err := rv.readBot(id)
	if err == nil {
		rv.memo.bots[id] = memoBot{row: b, found: found}
	}
	return b, found, err
}

func (rv Resolver) roleOf(id string) (string, error) {
	if rv.memo == nil {
		return rv.readRole(id)
	}
	if role, ok := rv.memo.roles[id]; ok {
		return role, nil
	}
	role, err := rv.readRole(id)
	if err == nil {
		rv.memo.roles[id] = role
	}
	return role, err
}

func (rv Resolver) readBot(id string) (botRow, bool, error) {
	var b botRow
	err := rv.DB.QueryRow(
		`SELECT id, name, project_id, managed_by, parent_bot_id, deleted_at, role, manager_use, hook_token FROM bots WHERE id = ?`,
		id,
	).Scan(db.StrictDests(&b.id, &b.name, &b.projectID, &b.managedBy, &b.parent, &b.deleted, &b.role, &b.managerUse, &b.hookToken)...)
	if errors.Is(err, sql.ErrNoRows) {
		return botRow{}, false, nil
	}
	if err != nil {
		return botRow{}, false, err
	}
	return b, true, nil
}

func (rv Resolver) project(id string) (projectRow, bool, error) {
	var p projectRow
	err := rv.DB.QueryRow(`SELECT id, mode, deleted_at, deputy_bot_id FROM projects WHERE id = ?`, id).Scan(db.StrictDests(&p.id, &p.mode, &p.deleted, &p.deputyBotID)...)
	if errors.Is(err, sql.ErrNoRows) {
		return projectRow{}, false, nil
	}
	if err != nil {
		return projectRow{}, false, err
	}
	return p, true, nil
}

func (rv Resolver) isShareBot(id string) (bool, error) {
	var n int
	err := rv.DB.QueryRow(`SELECT 1 FROM shared_bots WHERE bot_id = ?`, id).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (rv Resolver) readRole(id string) (string, error) {
	var patrol sql.NullString
	err := rv.DB.QueryRow(`SELECT bot_id FROM supervisors WHERE id = ?`, supervisorID).Scan(db.StrictDests(&patrol)...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if patrol.Valid && patrol.String == id {
		return "patrol", nil
	}
	var responder sql.NullString
	err = rv.DB.QueryRow(`SELECT bot_id FROM supervisor_roles WHERE role = 'responder'`).Scan(db.StrictDests(&responder)...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if responder.Valid && responder.String == id {
		return "responder", nil
	}
	return "", nil
}

func (rv Resolver) descendsOrIs(caller, target string) (bool, error) {
	var found int
	err := rv.DB.QueryRow(
		`WITH RECURSIVE owned(id) AS (
             SELECT id FROM bots WHERE id = ?
             UNION
             SELECT child.id FROM bots child JOIN owned parent ON child.parent_bot_id = parent.id
         )
         SELECT EXISTS(SELECT 1 FROM owned WHERE id = ?)`,
		caller, target,
	).Scan(&found)
	return found != 0, err
}

func (rv Resolver) projectInBotTree(caller, projectID string) (bool, error) {
	var found int
	err := rv.DB.QueryRow(
		`WITH RECURSIVE owned(id) AS (
             SELECT id FROM bots WHERE id = ?
             UNION
             SELECT child.id FROM bots child JOIN owned parent ON child.parent_bot_id = parent.id
         )
         SELECT EXISTS(SELECT 1 FROM bots b JOIN owned ON owned.id = b.id WHERE b.project_id = ?)`,
		caller, projectID,
	).Scan(&found)
	return found != 0, err
}

func (rv Resolver) rootProject(botID string) (string, bool, error) {
	var project sql.NullString
	err := rv.DB.QueryRow(
		`WITH RECURSIVE up(id, parent, project_id, depth) AS (
             SELECT id, parent_bot_id, project_id, 0 FROM bots WHERE id = ? AND deleted_at IS NULL
             UNION ALL
             SELECT b.id, b.parent_bot_id, b.project_id, up.depth + 1 FROM bots b JOIN up ON b.id = up.parent WHERE up.depth < 16
         )
         SELECT project_id FROM up WHERE parent IS NULL ORDER BY depth DESC LIMIT 1`,
		botID,
	).Scan(db.StrictDests(&project)...)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return project.String, project.Valid, err
}

func (rv Resolver) activeRelayDeputy(botID string) bool {
	var found bool
	err := rv.DB.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM relay_requests r JOIN bots b ON b.id = r.to_bot_id JOIN projects p ON p.id = b.project_id
          WHERE r.to_bot_id = ? AND p.deputy_bot_id = b.id AND p.mode = 'expert' AND p.deleted_at IS NULL
          AND r.redirected_from IS NOT NULL AND r.state IN ('pending','delivered'))`,
		botID,
	).Scan(db.StrictDests(&found)...)
	return err == nil && found
}

func (rv Resolver) senderMayWithdraw(turnID, sender string) bool {
	var n int
	err := rv.DB.QueryRow(
		`SELECT COUNT(*) FROM turns t JOIN messages m ON m.turn_id = t.id AND m.role = 'user'
         WHERE t.id = ? AND t.status = 'queued' AND m.relay_from = ? AND m.relay_unverified = 0`,
		turnID, sender,
	).Scan(&n)
	return err == nil && n > 0
}

func (rv Resolver) scalarString(query string, args ...any) (string, bool, error) {
	var v sql.NullString
	err := rv.DB.QueryRow(query, args...).Scan(db.StrictDests(&v)...)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v.String, v.Valid, nil
}
