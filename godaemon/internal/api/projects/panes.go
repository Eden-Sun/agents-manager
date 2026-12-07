package projects

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

const localHost = "local"

type pane struct {
	PaneID       string   `json:"pane_id"`
	Host         string   `json:"host"`
	WorkspaceID  *string  `json:"workspace_id"`
	TabID        *string  `json:"tab_id"`
	CWD          *string  `json:"cwd"`
	Kind         string   `json:"kind"`
	OwnerBotID   *string  `json:"owner_bot_id"`
	ProjectID    *string  `json:"project_id"`
	Purpose      *string  `json:"purpose"`
	Foreground   *string  `json:"foreground"`
	ReadOnly     bool     `json:"read_only"`
	ListenPorts  []uint16 `json:"listen_ports"`
	LastOutputAt string   `json:"last_output_at"`
	FirstSeen    string   `json:"first_seen"`
	LastSeen     string   `json:"last_seen"`
	GCOptin      bool     `json:"gc_optin"`
	OwnedBy      string   `json:"owned_by"`
	Label        *string  `json:"label"`
	Scratch      bool     `json:"scratch"`
	Orphaned     bool     `json:"orphaned"`
	Alias        *string  `json:"alias"`
}

func parsePorts(s sql.NullString) []uint16 {
	out := []uint16{}
	if !s.Valid {
		return out
	}
	for _, p := range strings.Split(s.String, ",") {
		p = strings.TrimPrefix(strings.TrimSpace(p), "+")
		if n, err := strconv.ParseUint(p, 10, 16); err == nil {
			out = append(out, uint16(n))
		}
	}
	return out
}

func aliasKey(p pane) (string, error) {
	var identity any
	if len(p.ListenPorts) > 0 {
		lowest := p.ListenPorts[0]
		for _, port := range p.ListenPorts[1:] {
			if port < lowest {
				lowest = port
			}
		}
		identity = []any{"port", lowest}
	} else {
		identity = []any{"command", p.Foreground}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode([]any{p.Host, p.CWD, identity}); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func loadAliases(d Deps, r *http.Request) (map[string]string, error) {
	rows, err := d.DB.QueryContext(r.Context(), "SELECT key, alias FROM pane_aliases")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, a string
		if err := rows.Scan(&k, &a); err != nil {
			return nil, err
		}
		out[k] = a
	}
	return out, rows.Err()
}

func panesForProject(d Deps, w http.ResponseWriter, r *http.Request) *apiError {
	id := r.PathValue("id")
	project, ok, err := findProject(r.Context(), d.DB, id)
	if err != nil {
		return dbError(err)
	}
	if !ok {
		return notFound("project")
	}
	rows, err := d.DB.QueryContext(r.Context(), `SELECT pane_id, host, workspace_id, tab_id, cwd, kind, owner_bot_id, project_id,
		purpose, foreground, listen_ports, last_output_at, first_seen, last_seen, gc_optin, owned_by, label, scratch, orphaned
		FROM panes WHERE host = ? AND project_id = ? ORDER BY kind, pane_id`, project.host, id)
	if err != nil {
		return dbError(err)
	}
	defer rows.Close()
	panes := []pane{}
	for rows.Next() {
		var p pane
		var workspace, tab, cwd, owner, projectID, purpose, foreground, ports, label sql.NullString
		var gc, scratch, orphaned int64
		if err := rows.Scan(&p.PaneID, &p.Host, &workspace, &tab, &cwd, &p.Kind, &owner, &projectID,
			&purpose, &foreground, &ports, &p.LastOutputAt, &p.FirstSeen, &p.LastSeen, &gc, &p.OwnedBy, &label, &scratch, &orphaned); err != nil {
			return dbError(err)
		}
		p.WorkspaceID = nullStr(workspace)
		p.TabID = nullStr(tab)
		p.CWD = nullStr(cwd)
		p.OwnerBotID = nullStr(owner)
		p.ProjectID = nullStr(projectID)
		p.Purpose = nullStr(purpose)
		p.Foreground = nullStr(foreground)
		p.ListenPorts = parsePorts(ports)
		p.ReadOnly = len(p.ListenPorts) > 0 || (p.Host != localHost && p.Kind == "service")
		p.GCOptin = gc != 0
		p.Label = nullStr(label)
		p.Scratch = scratch != 0
		p.Orphaned = orphaned != 0
		panes = append(panes, p)
	}
	if err := rows.Err(); err != nil {
		return dbError(err)
	}
	aliases, err := loadAliases(d, r)
	if err != nil {
		return dbError(err)
	}
	for i := range panes {
		key, err := aliasKey(panes[i])
		if err != nil {
			return dbError(err)
		}
		if a, ok := aliases[key]; ok {
			panes[i].Alias = &a
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"project_id": id, "host": project.host, "panes": panes})
	return nil
}
