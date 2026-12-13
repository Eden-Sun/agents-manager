package preview

import (
	"context"
	"database/sql"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const restrictionPending = "預覽仍在監聽或尚未確認停止。\n連接埠："

const (
	sqlRow      = "SELECT * FROM bot_previews WHERE bot_id = ?"
	sqlLiveRows = "SELECT * FROM bot_previews WHERE status IN ('starting','running')\n         OR (status = 'failed' AND error LIKE ?)"
	sqlStateMap = "SELECT * FROM bot_previews WHERE status != 'off'"
	sqlPut      = "INSERT INTO bot_previews (bot_id, host, pane_id, port, dir, status, error, started_at, updated_at, source, pid, command, kind)\n" +
		"         VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)\n" +
		"         ON CONFLICT(bot_id) DO UPDATE SET host=excluded.host, pane_id=excluded.pane_id, port=excluded.port,\n" +
		"           dir=excluded.dir, status=excluded.status, error=excluded.error, started_at=excluded.started_at,\n" +
		"           updated_at=excluded.updated_at, source=excluded.source, pid=excluded.pid,\n" +
		"           command=excluded.command, kind=excluded.kind"
	sqlPaneReused = "SELECT EXISTS(\n" +
		"           SELECT 1 FROM runs r2\n" +
		"           JOIN bots b2 ON b2.id = r2.bot_id\n" +
		"           JOIN projects p2 ON p2.id = b2.project_id\n" +
		"           WHERE p2.host = ? AND r2.pane_id = ? AND r2.state IN ('starting','running','stopping')\n" +
		"         ) OR EXISTS(\n" +
		"           SELECT 1 FROM panes pn WHERE pn.host = ? AND pn.pane_id = ? AND pn.first_seen > ?\n" +
		"         )"
	sqlLiveProjects = "SELECT host, path FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at"
)

type Row struct {
	BotID     string
	Host      string
	PaneID    *string
	Port      *int64
	Dir       *string
	Status    string
	Error     *string
	StartedAt *string
	UpdatedAt string
	Source    string
	PID       *int64
	Command   *string
	Kind      *string
}

func (r Row) status() Status { return ParseStatus(r.Status) }

func (r Row) attached() bool { return r.Source == SourceAttached }

func (r Row) RestrictionPending() bool {
	return r.status() == StatusFailed && r.Error != nil && strings.HasPrefix(*r.Error, restrictionPending)
}

func (r Row) pendingPortsAndError() ([]uint16, string, bool) {
	if r.Error == nil {
		return nil, "", false
	}
	rest, ok := strings.CutPrefix(*r.Error, restrictionPending)
	if !ok {
		return nil, "", false
	}
	list, original, ok := strings.Cut(rest, "\n")
	if !ok {
		return nil, "", false
	}
	var ports []uint16
	for _, p := range strings.Split(list, ", ") {
		v, ok := parseU16(p)
		if !ok {
			return nil, "", false
		}
		ports = append(ports, v)
	}
	return ports, original, true
}

func (r Row) tracked() bool {
	return r.status().IsLive() || r.RestrictionPending()
}

func optStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func optInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func (r Row) Body() map[string]any {
	if r.status() == StatusOff {
		b := offBody()
		if r.Error != nil {
			b["error"] = *r.Error
		}
		return b
	}
	return map[string]any{
		"status":     r.Status,
		"port":       optInt(r.Port),
		"dir":        optStr(r.Dir),
		"pane_id":    optStr(r.PaneID),
		"error":      optStr(r.Error),
		"started_at": optStr(r.StartedAt),
		"source":     r.Source,
		"pid":        optInt(r.PID),
		"command":    optStr(r.Command),
		"kind":       optStr(r.Kind),
		"host":       r.Host,
	}
}

func offBody() map[string]any {
	return map[string]any{"status": "off"}
}

func scanRows(rows *sql.Rows) ([]Row, error) {
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		if err := rows.Scan(db.StrictDests(&r.BotID, &r.Host, &r.PaneID, &r.Port, &r.Dir, &r.Status, &r.Error, &r.StartedAt, &r.UpdatedAt, &r.Source, &r.PID, &r.Command, &r.Kind)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func queryRows(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]Row, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

func loadRow(ctx context.Context, s *db.CoreStore, botID string) (*Row, error) {
	var out []Row
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryRows(ctx, q, sqlRow, botID)
		return err
	})
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return &out[0], nil
}

func liveRows(ctx context.Context, s *db.CoreStore) ([]Row, error) {
	var out []Row
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryRows(ctx, q, sqlLiveRows, restrictionPending+"%")
		return err
	})
	return out, err
}

func takenPorts(ctx context.Context, s *db.CoreStore) (map[uint16]bool, error) {
	rows, err := liveRows(ctx, s)
	if err != nil {
		return nil, err
	}
	ports := map[uint16]bool{}
	for _, r := range rows {
		if r.Port != nil && *r.Port >= 0 && *r.Port <= 65535 {
			ports[uint16(*r.Port)] = true
		}
		if pending, _, ok := r.pendingPortsAndError(); ok {
			for _, p := range pending {
				ports[p] = true
			}
		}
	}
	return ports, nil
}

func put(ctx context.Context, s *db.CoreStore, r Row) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlPut, r.BotID, r.Host, r.PaneID, r.Port, r.Dir, r.Status, r.Error, r.StartedAt, r.UpdatedAt, r.Source, r.PID, r.Command, r.Kind)
		return err
	})
}

func StateMap(ctx context.Context, s *db.CoreStore) (map[string]map[string]any, error) {
	var rows []Row
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		rows, err = queryRows(ctx, q, sqlStateMap)
		return err
	}); err != nil {
		return nil, err
	}
	out := make(map[string]map[string]any, len(rows))
	for _, r := range rows {
		out[r.BotID] = map[string]any{"status": r.Status, "port": optInt(r.Port), "source": r.Source}
	}
	return out, nil
}

func paneReused(ctx context.Context, s *db.CoreStore, host, pane, updatedAt string) (bool, error) {
	var reused bool
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlPaneReused, host, pane, host, pane, updatedAt)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return sql.ErrNoRows
		}
		var v int64
		if err := rows.Scan(db.StrictDests(&v)...); err != nil {
			return err
		}
		reused = v != 0
		return rows.Err()
	})
	return reused, err
}

func projectRoots(ctx context.Context, s *db.CoreStore, host string) []string {
	var out []string
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlLiveProjects)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h, p string
			if err := rows.Scan(db.StrictDests(&h, &p)...); err != nil {
				return err
			}
			if h == host {
				out = append(out, p)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil
	}
	return out
}

func portsList(ports []uint16) string {
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(int(p))
	}
	return strings.Join(parts, ", ")
}
