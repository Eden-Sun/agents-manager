package projectrelocate

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	IntentKind = "project_relocate"

	journalTTLSecs int64 = 7 * 24 * 3600

	openJournalSQL = `SELECT id, payload_json FROM intents WHERE kind = 'project_relocate' AND subject_id = ?
         AND status IN ('pending','running') ORDER BY created_at DESC LIMIT 1`

	openJournalsSQL = `SELECT id, subject_id, payload_json FROM intents WHERE kind = 'project_relocate' AND host = ?
         AND status IN ('pending','running') ORDER BY created_at`

	insertJournalSQL = `INSERT INTO intents (id, kind, subject_id, host, payload_json, status, created_at, updated_at, expires_at)
         VALUES (?, 'project_relocate', ?, ?, ?, 'pending', ?, ?, ?)`

	journalOpenSQL = `SELECT EXISTS(SELECT 1 FROM intents WHERE id = ? AND kind = 'project_relocate' AND status IN ('pending','running'))`

	finishJournalSQL = `UPDATE intents SET status = ?, last_error = COALESCE(?, last_error), updated_at = ?
         WHERE id = ? AND kind = 'project_relocate' AND status IN ('pending','running')`
)

var errJournalClosed = errors.New("this project move was already finished or abandoned elsewhere")

type journal struct {
	ID    string `json:"-"`
	Old   string `json:"old"`
	New   string `json:"new"`
	Label string `json:"label"`
	Home  string `json:"home"`
}

func (j journal) relocation(host string) core.Relocation {
	return core.Relocation{Old: j.Old, New: j.New, Host: host, Label: j.Label, Home: j.Home, Intent: j.ID}
}

func decodeJournal(id, payload string) (journal, error) {
	var j journal
	if err := json.Unmarshal([]byte(payload), &j); err != nil {
		return journal{}, err
	}
	if j.Old == "" || j.New == "" {
		return journal{}, errors.New("project move journal has no old or new path")
	}
	j.ID = id
	return j, nil
}

func (r Relocator) openJournal(ctx context.Context, q db.CoreConn, projectID string) (*journal, error) {
	rows, err := q.QueryContext(ctx, openJournalSQL, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var id, payload string
	if err := rows.Scan(&id, &payload); err != nil {
		return nil, err
	}
	j, err := decodeJournal(id, payload)
	if err != nil {
		return nil, err
	}
	return &j, rows.Err()
}

func (r Relocator) Begin(ctx context.Context, projectID string, rel *core.Relocation) error {
	if rel == nil || rel.Intent != "" {
		return nil
	}
	body, err := json.Marshal(journal{Old: rel.Old, New: rel.New, Label: rel.Label, Home: rel.Home})
	if err != nil {
		return upstream(err)
	}
	id, now := db.NewULID(), db.Now()
	if err := r.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, insertJournalSQL, id, projectID, rel.Host, string(body), now, now, db.IsoIn(journalTTLSecs))
		return err
	}); err != nil {
		return upstream(err)
	}
	rel.Intent = id
	return nil
}

func (r Relocator) Abandon(ctx context.Context, rel core.Relocation, why string) {
	if rel.Intent == "" {
		return
	}
	if err := r.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, finishJournalSQL, "abandoned", why, db.Now(), rel.Intent)
		return err
	}); err != nil {
		slog.Warn("could not close the project move journal; it will be checked again on the next move or restart", "intent", rel.Intent, "error", err)
	}
}

func completeJournal(ctx context.Context, q db.CoreConn, id string) error {
	if id == "" {
		return nil
	}
	res, err := q.ExecContext(ctx, finishJournalSQL, "done", nil, db.Now(), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errJournalClosed
	}
	return nil
}

func (r Relocator) resume(ctx context.Context, project *db.Project, open *journal, newPath string) (*core.Relocation, bool, error) {
	if open == nil {
		return nil, false, nil
	}
	current := strings.TrimRight(project.Path, "/")
	if current != open.New {
		r.Abandon(ctx, open.relocation(project.Host), "the project path in config.toml never moved to the new path")
		return nil, false, nil
	}
	if newPath != open.New {
		return nil, true, ports.NewLcConflict("relocate_pending", map[string]any{"project_id": project.ID, "host": project.Host, "old": open.Old, "new": open.New})
	}
	rel := open.relocation(project.Host)
	set, err := r.lockIdle(ctx, project.ID)
	if err != nil {
		return nil, true, err
	}
	still, err := r.journalOpen(ctx, open.ID)
	if err != nil || !still {
		set()
		if err != nil {
			return nil, true, upstream(err)
		}
		return nil, true, errJournalClosed
	}
	rel.Release = set
	return &rel, true, nil
}

func (r Relocator) journalOpen(ctx context.Context, id string) (bool, error) {
	var open bool
	err := r.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, journalOpenSQL, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&open)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return open, err
}

func (r Relocator) RecoverHost(ctx context.Context, host string) {
	if r.Store == nil {
		return
	}
	type pending struct {
		project string
		j       journal
	}
	var open []pending
	if err := r.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, openJournalsSQL, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, project, payload string
			if err := rows.Scan(&id, &project, &payload); err != nil {
				return err
			}
			j, err := decodeJournal(id, payload)
			if err != nil {
				slog.Error("unreadable project move journal; check the project's paths by hand", "intent", id, "project_id", project, "error", err)
				continue
			}
			open = append(open, pending{project, j})
		}
		return rows.Err()
	}); err != nil {
		slog.Warn("cannot read unfinished project moves", "host", host, "error", err)
		return
	}
	for _, p := range open {
		if err := r.recoverOne(ctx, p.project, host, p.j); err != nil {
			slog.Warn("unfinished project move is still open; resending the same path or the next restart will try again", "intent", p.j.ID, "project_id", p.project, "error", err)
		}
	}
}

func (r Relocator) recoverOne(ctx context.Context, projectID, host string, j journal) error {
	var project *db.Project
	if err := r.Store.Read(func(q db.CoreConn) error {
		var err error
		project, err = db.ProjectByID(ctx, q, projectID)
		return err
	}); err != nil {
		return err
	}
	rel := j.relocation(host)
	if project == nil || project.DeletedAt != nil {
		r.Abandon(ctx, rel, "the project is gone")
		return nil
	}
	switch strings.TrimRight(project.Path, "/") {
	case j.Old:
		r.Abandon(ctx, rel, "the project path in config.toml never moved to the new path")
		return nil
	case j.New:
	default:
		return errors.New("the project path is neither the old nor the new path of the move")
	}
	unlock, err := r.lockIdle(ctx, projectID)
	if err != nil {
		return err
	}
	defer unlock()
	if err := r.RewriteDB(ctx, projectID, rel); err != nil {
		return err
	}
	slog.Warn("finished an interrupted project move", "project_id", projectID, "old", j.Old, "new", j.New)
	return nil
}
