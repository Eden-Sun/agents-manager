package intents

import (
	"context"
	"database/sql"
	"errors"
	"maps"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	promoteProtectionKind = "promote_retirement_protection"
	promoteProtectionID   = "promote-retirement:"
	sqlOpenPromoteID      = "SELECT COALESCE(id,'') FROM intents WHERE kind='promote' AND subject_id=? AND status IN ('pending','running')"
	sqlPromoteNote        = "SELECT body FROM supervisor_notes WHERE id=? AND kind=? AND supervisor_id=?"
	sqlSavePromoteNote    = `INSERT INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at) VALUES (?,?,?,?,1,?)
		ON CONFLICT(id) DO UPDATE SET body=excluded.body, version=supervisor_notes.version+1, created_at=excluded.created_at
		WHERE supervisor_notes.kind=excluded.kind AND supervisor_notes.supervisor_id=excluded.supervisor_id`
	sqlLegacyPromote = `SELECT b.id AS child_id, i.id AS intent_id, r.id AS run_id,
		i.created_at AS intent_at, i.rowid AS intent_order, r.started_at AS run_at, r.rowid AS run_order
		FROM intents i JOIN bots b ON b.id=i.subject_id JOIN runs r ON r.bot_id=b.id
		WHERE i.kind='promote' AND i.status IN ('pending','running','abandoned','failed')
		AND b.managed_by='child' AND b.deleted_at IS NULL
		AND (?='' OR b.id=?)
		AND COALESCE(i.last_error,'') NOT IN ('checkpoint failed; rolled back','the child was never stopped')
		AND r.state IN ('stopped','exited') AND julianday(r.ended_at)>=julianday(i.created_at)
		AND CASE WHEN json_valid(i.payload_json) THEN
			json_extract(i.payload_json,'$.protection_version') IS NULL
			AND r.native_session_id=json_extract(i.payload_json,'$.session_id')
			AND (json_extract(i.payload_json,'$.source') IS NULL OR r.transcript_path=json_extract(i.payload_json,'$.source'))
		ELSE 1 END`
	sqlBackfillPromote = `INSERT OR IGNORE INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at)
		SELECT ? || child_id, child_id, ?, json_object('intent_id', COALESCE(
			(SELECT current.id FROM intents current WHERE current.kind='promote' AND current.subject_id=child_id
			AND current.status IN ('pending','running')), intent_id), 'run_id', run_id), 1, ?
		FROM (` + sqlLegacyPromote + `)
		ORDER BY intent_at DESC, intent_order DESC, run_at DESC, run_order DESC`
)

var ErrPromoteInProgress = errors.New("an open promote already owns the child")
var ErrPromoteSuperseded = errors.New("the promote intent no longer owns the child")

type promoteProtection struct {
	IntentID string `json:"intent_id"`
	RunID    string `json:"run_id"`
}

func promoteNoteOn(ctx context.Context, q db.CoreConn, childID string) (*promoteProtection, error) {
	var body sql.NullString
	if err := scalar(ctx, q, &body, sqlPromoteNote, promoteProtectionID+childID, promoteProtectionKind, childID); err != nil || !body.Valid {
		return nil, err
	}
	var note promoteProtection
	if err := serdejson.UnmarshalString(body.String, &note); err != nil {
		return nil, err
	}
	return &note, nil
}

func savePromoteNoteOn(ctx context.Context, q db.CoreConn, childID string, note promoteProtection) error {
	body, err := encode(note)
	if err != nil {
		return err
	}
	n, err := affected(q.ExecContext(ctx, sqlSavePromoteNote, promoteProtectionID+childID, childID, promoteProtectionKind, body, db.Now()))
	if err == nil && n != 1 {
		return errors.New("the promote protection note key is already in use")
	}
	return err
}

func backfillPromoteProtectionOn(ctx context.Context, q db.CoreConn, childID string) error {
	_, err := q.ExecContext(ctx, sqlBackfillPromote, promoteProtectionID, promoteProtectionKind, db.Now(), childID, childID)
	return err
}

func (s *Store) BackfillPromoteProtection(ctx context.Context) error {
	if err := s.ready(); err != nil {
		return err
	}
	return s.Core.Write(ctx, func(q db.CoreConn) error { return backfillPromoteProtectionOn(ctx, q, "") })
}

func (s *Store) BeginPromote(ctx context.Context, childID, host, boot, recordedRunID string, payload map[string]any, ttlSecs int64) (string, error) {
	if err := s.ready(); err != nil {
		return "", err
	}
	payload = maps.Clone(payload)
	if payload == nil {
		payload = make(map[string]any)
	}
	payload["protection_version"] = 1
	body, err := encode(payload)
	if err != nil {
		return "", err
	}
	id := db.NewULID()
	err = s.Core.Write(ctx, func(q db.CoreConn) error {
		if open, err := openPromoteOn(ctx, q, childID); err != nil {
			return err
		} else if open.Valid {
			return ErrPromoteInProgress
		}
		if err := backfillPromoteProtectionOn(ctx, q, childID); err != nil {
			return err
		}
		now := db.Now()
		if _, err := q.ExecContext(ctx, `INSERT INTO intents (id,kind,subject_id,host,payload_json,step,status,owner_boot,attempts,created_at,updated_at,expires_at)
			VALUES (?,'promote',?,?,?,'staging','running',?,1,?,?,?)`, id, childID, host, body, boot, now, now, db.IsoIn(ttlSecs)); err != nil {
			return err
		}
		note, err := promoteNoteOn(ctx, q, childID)
		if err != nil {
			return err
		}
		if note != nil && note.IntentID != "" {
			note.IntentID = id
			return savePromoteNoteOn(ctx, q, childID, *note)
		}
		if recordedRunID != "" {
			return savePromoteNoteOn(ctx, q, childID, promoteProtection{IntentID: id, RunID: recordedRunID})
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

func openPromoteOn(ctx context.Context, q db.CoreConn, childID string) (sql.NullString, error) {
	var id sql.NullString
	err := scalar(ctx, q, &id, sqlOpenPromoteID, childID)
	return id, err
}

func PromoteProtectedOn(ctx context.Context, q db.CoreConn, childID string) (bool, error) {
	open, err := openPromoteOn(ctx, q, childID)
	if err != nil || open.Valid {
		return open.Valid, err
	}
	note, err := promoteNoteOn(ctx, q, childID)
	if err != nil || note != nil {
		return note != nil && note.IntentID != "", err
	}
	var legacy int64
	err = scalar(ctx, q, &legacy, "SELECT EXISTS("+sqlLegacyPromote+")", childID, childID)
	return legacy != 0, err
}

func CheckPromoteNoteOwnerOn(ctx context.Context, q db.CoreConn, childID, intentID string) error {
	note, err := promoteNoteOn(ctx, q, childID)
	if err == nil && note != nil && note.IntentID != "" && note.IntentID != intentID {
		return ErrPromoteSuperseded
	}
	return err
}

func CheckPromoteOwnerOn(ctx context.Context, q db.CoreConn, childID, intentID string) error {
	open, err := openPromoteOn(ctx, q, childID)
	if err != nil {
		return err
	}
	if !open.Valid || open.String != intentID {
		return ErrPromoteSuperseded
	}
	return CheckPromoteNoteOwnerOn(ctx, q, childID, intentID)
}

func ProtectPromoteStopOn(ctx context.Context, q db.CoreConn, childID, runID, intentID string) (bool, error) {
	if err := CheckPromoteOwnerOn(ctx, q, childID, intentID); err != nil {
		return false, err
	}
	note, err := promoteNoteOn(ctx, q, childID)
	if err != nil || (note != nil && note.IntentID != "") {
		return false, err
	}
	err = savePromoteNoteOn(ctx, q, childID, promoteProtection{IntentID: intentID, RunID: runID})
	return err == nil, err
}

func ReleaseUnsentPromoteStopOn(ctx context.Context, q db.CoreConn, childID, runID, intentID string) error {
	note, err := promoteNoteOn(ctx, q, childID)
	if err != nil || note == nil || note.IntentID != intentID || note.RunID != runID {
		return err
	}
	if err := CheckPromoteOwnerOn(ctx, q, childID, intentID); err != nil {
		return err
	}
	return savePromoteNoteOn(ctx, q, childID, promoteProtection{})
}

func clearPromoteProtectionOn(ctx context.Context, q db.CoreConn, childID string) error {
	note, err := promoteNoteOn(ctx, q, childID)
	if err != nil {
		return err
	}
	if note == nil {
		var history int64
		if err := scalar(ctx, q, &history, "SELECT EXISTS(SELECT 1 FROM intents WHERE kind='promote' AND subject_id=?)", childID); err != nil || history == 0 {
			return err
		}
	}
	return savePromoteNoteOn(ctx, q, childID, promoteProtection{})
}

func CompletePromoteRetirementOn(ctx context.Context, q db.CoreConn, childID, intentID string) error {
	if err := clearPromoteProtectionOn(ctx, q, childID); err != nil {
		return err
	}
	n, err := affected(q.ExecContext(ctx, sqlFinish, "done", nil, db.Now(), intentID))
	if err == nil && n != 1 {
		return ErrPromoteSuperseded
	}
	return err
}

func CancelPromoteForDeleteOn(ctx context.Context, q db.CoreConn, childID string) error {
	open, err := openPromoteOn(ctx, q, childID)
	if err != nil {
		return err
	}
	if open.Valid {
		if _, err := q.ExecContext(ctx, sqlFinish, "abandoned", "the original child was deleted", db.Now(), open.String); err != nil {
			return err
		}
	}
	return clearPromoteProtectionOn(ctx, q, childID)
}
