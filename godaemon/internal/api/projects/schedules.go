package projects

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	apischedules "github.com/Eden-Sun/agents-manager/godaemon/internal/api/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func schedulesForProject(d deps.Deps, w http.ResponseWriter, r *http.Request) *apiError {
	if !axumbody.Path(w, r, "id") {
		return nil
	}
	if apischedules.BotReadStaysOnRust(r) {
		deps.Proxy(w, r)
		return nil
	}
	ctx := r.Context()
	rows, err := d.DB.QueryContext(ctx, `SELECT `+dbview.ScheduleColumns+` FROM schedules WHERE project_id = ? AND deleted_at IS NULL ORDER BY created_at, id`, r.PathValue("id"))
	if err != nil {
		return dbError(err)
	}
	list := []dbview.Schedule{}
	for rows.Next() {
		sc, err := dbview.ScanSchedule(rows)
		if err != nil {
			rows.Close()
			return dbError(err)
		}
		list = append(list, sc)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return dbError(err)
	}
	rows.Close()
	for i := range list {
		if err := dbview.Enrich(ctx, d.DB, &list[i]); err != nil {
			return dbError(err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": list})
	return nil
}
