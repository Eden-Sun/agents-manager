package health

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const incidentColumns = "id, kind, resource, severity, status, detail_json, occurrences, first_seen_at, last_seen_at, resolved_at"

const (
	sqlInsertIncident = `INSERT OR IGNORE INTO supervisor_incidents
           (id, supervisor_id, kind, resource, severity, status, detail_json, occurrences, first_seen_at, last_seen_at)
         VALUES (?,?,?,?,?, 'open', ?, 1, ?, ?)`
	sqlRefreshIncident = `UPDATE supervisor_incidents SET last_seen_at=?, occurrences=occurrences+1, severity=?, detail_json=?
              WHERE supervisor_id=? AND kind=? AND resource=? AND status='open'`
	sqlSelectOpenIncident = `WHERE supervisor_id=? AND kind=? AND resource=? AND status='open'`
	sqlResolveIncident    = `UPDATE supervisor_incidents SET status='resolved', resolved_at=?, last_seen_at=? WHERE id=?`
	sqlIncidentByID       = `WHERE id=?`
	sqlOpenIncidents      = `WHERE supervisor_id=? AND status='open' ORDER BY first_seen_at ASC`
	sqlIncidents          = `WHERE supervisor_id=? ORDER BY first_seen_at DESC LIMIT ?`
)

type Incident struct {
	ID          string
	Kind        string
	Resource    string
	Severity    string
	Status      string
	DetailJSON  string
	Occurrences int64
	FirstSeenAt string
	LastSeenAt  string
	ResolvedAt  *string
}

func (i Incident) ToJSON() map[string]any {
	var detail any = map[string]any{}
	var parsed map[string]any
	if err := serdejson.UnmarshalString(i.DetailJSON, &parsed); err == nil {
		detail = parsed
	}
	return map[string]any{
		"id":            i.ID,
		"kind":          i.Kind,
		"resource":      i.Resource,
		"severity":      i.Severity,
		"status":        i.Status,
		"detail":        detail,
		"occurrences":   i.Occurrences,
		"first_seen_at": i.FirstSeenAt,
		"last_seen_at":  i.LastSeenAt,
		"resolved_at":   i.ResolvedAt,
	}
}

func scanIncident(r *sql.Rows) (Incident, error) {
	var i Incident
	err := r.Scan(db.StrictDests(&i.ID, &i.Kind, &i.Resource, &i.Severity, &i.Status, &i.DetailJSON, &i.Occurrences, &i.FirstSeenAt, &i.LastSeenAt, &i.ResolvedAt)...)
	return i, err
}

func queryIncidents(ctx context.Context, q db.CoreConn, where string, args ...any) ([]Incident, error) {
	r, err := q.QueryContext(ctx, "SELECT "+incidentColumns+" FROM supervisor_incidents "+where, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []Incident
	for r.Next() {
		i, err := scanIncident(r)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, r.Err()
}

func openIncidentRow(ctx context.Context, q db.CoreConn, kind, resource string) (Incident, error) {
	rows, err := queryIncidents(ctx, q, sqlSelectOpenIncident, store.SupervisorID, kind, resource)
	if err != nil {
		return Incident{}, err
	}
	if len(rows) == 0 {
		return Incident{}, sql.ErrNoRows
	}
	return rows[0], nil
}

func OpenIncident(ctx context.Context, s *db.CoreStore, kind, resource, severity string, detail map[string]any, notify bool) (Incident, bool, error) {
	detailJSON, err := json.Marshal(detail)
	if err != nil {
		return Incident{}, false, err
	}
	now := db.Now()
	var row Incident
	var opened bool
	err = s.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlInsertIncident, db.NewULID(), store.SupervisorID, kind, resource, severity, string(detailJSON), now, now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		opened = n > 0
		if !opened {
			if _, err := q.ExecContext(ctx, sqlRefreshIncident, now, severity, string(detailJSON), store.SupervisorID, kind, resource); err != nil {
				return err
			}
		}
		row, err = openIncidentRow(ctx, q, kind, resource)
		if err != nil {
			return err
		}
		if opened && notify {
			_, _, err = supervisorinbox.PushInboxTx(ctx, q, "incident:"+row.ID+":opened", "incident_opened", nil, nil, nil,
				map[string]any{"incident": row.ToJSON()})
		}
		return err
	})
	if err != nil {
		return Incident{}, false, err
	}
	return row, opened, nil
}

func ResolveIncident(ctx context.Context, s *db.CoreStore, kind, resource string, notify bool) (*Incident, error) {
	var out *Incident
	err := s.Write(ctx, func(q db.CoreConn) error {
		row, err := openIncidentRow(ctx, q, kind, resource)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		now := db.Now()
		if _, err := q.ExecContext(ctx, sqlResolveIncident, now, now, row.ID); err != nil {
			return err
		}
		rows, err := queryIncidents(ctx, q, sqlIncidentByID, row.ID)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		out = &rows[0]
		if notify {
			_, _, err = supervisorinbox.PushInboxTx(ctx, q, "incident:"+out.ID+":resolved", "incident_resolved", nil, nil, nil,
				map[string]any{"incident": out.ToJSON()})
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func OpenIncidents(ctx context.Context, s *db.CoreStore) ([]Incident, error) {
	var out []Incident
	err := s.Read(func(q db.CoreConn) error {
		rows, err := queryIncidents(ctx, q, sqlOpenIncidents, store.SupervisorID)
		out = rows
		return err
	})
	return out, err
}

func Incidents(ctx context.Context, s *db.CoreStore, limit int64) ([]Incident, error) {
	var out []Incident
	err := s.Read(func(q db.CoreConn) error {
		rows, err := queryIncidents(ctx, q, sqlIncidents, store.SupervisorID, limit)
		out = rows
		return err
	})
	return out, err
}
