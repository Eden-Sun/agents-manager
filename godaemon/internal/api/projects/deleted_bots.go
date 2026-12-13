package projects

import (
	"database/sql"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type deletedBot struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	Model     *string `json:"model"`
	DeletedAt string  `json:"deleted_at"`
}

func deletedBots(d deps.Deps, w http.ResponseWriter, r *http.Request) *apiError {
	if !axumbody.Path(w, r, "id") {
		return nil
	}
	id := r.PathValue("id")
	_, ok, err := findProject(r.Context(), d.DB, id)
	if err != nil {
		return dbError(err)
	}
	if !ok {
		return notFound("project")
	}
	rows, err := d.DB.QueryContext(r.Context(), `SELECT id, name, kind, model, deleted_at FROM bots
		WHERE project_id = ? AND deleted_at IS NOT NULL AND managed_by = 'user' AND parent_bot_id IS NULL
		ORDER BY deleted_at DESC, id`, id)
	if err != nil {
		return dbError(err)
	}
	defer rows.Close()
	bots := []deletedBot{}
	for rows.Next() {
		var b deletedBot
		var model sql.NullString
		if err := rows.Scan(db.StrictDests(&b.ID, &b.Name, &b.Kind, &model, &b.DeletedAt)...); err != nil {
			return dbError(err)
		}
		b.Model = dbview.NullStr(model)
		bots = append(bots, b)
	}
	if err := rows.Err(); err != nil {
		return dbError(err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"bots": bots})
	return nil
}
