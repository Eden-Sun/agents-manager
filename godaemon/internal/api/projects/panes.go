package projects

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func panesForProject(d deps.Deps, w http.ResponseWriter, r *http.Request) *apiError {
	if !axumbody.Path(w, r, "id") {
		return nil
	}
	ctx := r.Context()
	id := r.PathValue("id")
	project, ok, err := findProject(ctx, d.DB, id)
	if err != nil {
		return dbError(err)
	}
	if !ok {
		return notFound("project")
	}
	list, err := dbview.Panes(ctx, d.DB, `WHERE host = ? AND project_id = ? ORDER BY kind, pane_id`, project.host, id)
	if err != nil {
		return dbError(err)
	}
	aliases, err := dbview.Aliases(ctx, d.DB)
	if err != nil {
		return dbError(err)
	}
	if err := dbview.ApplyAliases(list, aliases); err != nil {
		return dbError(err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"project_id": id, "host": project.host, "panes": list})
	return nil
}
