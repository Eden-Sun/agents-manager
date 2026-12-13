package dbview

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"

	coredb "github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const LocalHost = "local"

const PaneColumns = `pane_id, host, workspace_id, tab_id, cwd, kind, owner_bot_id, project_id, purpose, foreground,
	listen_ports, last_output_at, first_seen, last_seen, gc_optin, owned_by, label, scratch, orphaned`

type Pane struct {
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

func ParsePorts(s sql.NullString) []uint16 {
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

func ScanPane(s RowScanner) (Pane, error) {
	var p Pane
	var workspace, tab, cwd, owner, projectID, purpose, foreground, ports, label sql.NullString
	var gc, scratch, orphaned int64
	err := s.Scan(coredb.StrictDests(&p.PaneID, &p.Host, &workspace, &tab, &cwd, &p.Kind, &owner, &projectID,
		&purpose, &foreground, &ports, &p.LastOutputAt, &p.FirstSeen, &p.LastSeen, &gc, &p.OwnedBy, &label, &scratch, &orphaned)...)
	if err != nil {
		return Pane{}, err
	}
	p.WorkspaceID = NullStr(workspace)
	p.TabID = NullStr(tab)
	p.CWD = NullStr(cwd)
	p.OwnerBotID = NullStr(owner)
	p.ProjectID = NullStr(projectID)
	p.Purpose = NullStr(purpose)
	p.Foreground = NullStr(foreground)
	p.ListenPorts = ParsePorts(ports)
	p.ReadOnly = len(p.ListenPorts) > 0 || (p.Host != LocalHost && p.Kind == "service")
	p.GCOptin = gc != 0
	p.Label = NullStr(label)
	p.Scratch = scratch != 0
	p.Orphaned = orphaned != 0
	return p, nil
}

func Panes(ctx context.Context, db *sql.DB, tail string, args ...any) ([]Pane, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+PaneColumns+" FROM panes "+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Pane{}
	for rows.Next() {
		p, err := ScanPane(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func AliasKey(p Pane) (string, error) {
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

func Aliases(ctx context.Context, db *sql.DB) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT key, alias FROM pane_aliases")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, a string
		if err := rows.Scan(coredb.StrictDests(&k, &a)...); err != nil {
			return nil, err
		}
		out[k] = a
	}
	return out, rows.Err()
}

func ApplyAliases(panes []Pane, aliases map[string]string) error {
	for i := range panes {
		key, err := AliasKey(panes[i])
		if err != nil {
			return err
		}
		if a, ok := aliases[key]; ok {
			panes[i].Alias = &a
		}
	}
	return nil
}
