package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/persona"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const SupervisorID = supervisorinbox.SupervisorID

const HandoffNotesKept int64 = 20

type Supervisor struct {
	ID                string  `db:"id"`
	BotID             *string `db:"bot_id"`
	ProjectID         *string `db:"project_id"`
	Cwd               *string `db:"cwd"`
	Identity          string  `db:"identity"`
	Effort            string  `db:"effort"`
	ActiveModel       string  `db:"active_model"`
	Generation        int64   `db:"generation"`
	Status            string  `db:"status"`
	StatusDetail      *string `db:"status_detail"`
	FallbackTries     int64   `db:"fallback_tries"`
	CooldownUntil     *string `db:"cooldown_until"`
	QuotaResetAt      *string `db:"quota_reset_at"`
	Summary           *string `db:"summary"`
	SummaryVersion    int64   `db:"summary_version"`
	DesiredRunning    int64   `db:"desired_running"`
	WatchdogAttempts  int64   `db:"watchdog_attempts"`
	WatchdogNextAt    *string `db:"watchdog_next_at"`
	LastNotifyAt      *string `db:"last_notify_at"`
	PersonaText       *string `db:"persona_text"`
	PersonaVersion    int64   `db:"persona_version"`
	PersonaHash       *string `db:"persona_hash"`
	PersonaSource     *string `db:"persona_source"`
	PersonaUpdatedAt  *string `db:"persona_updated_at"`
	PersonaSeedHash   *string `db:"persona_seed_hash"`
	WatchdogGaveUpAt  *string `db:"watchdog_gave_up_at"`
	WatchdogLastError *string `db:"watchdog_last_error"`
	CreatedAt         string  `db:"created_at"`
	UpdatedAt         string  `db:"updated_at"`
}

func (s Supervisor) WantsRunning() bool {
	return s.DesiredRunning != 0
}

func GetOrInit(ctx context.Context, s *db.CoreStore) (*Supervisor, error) {
	sup, err := readSupervisor(ctx, s)
	if err != nil || sup != nil {
		return sup, err
	}
	now := db.Now()
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, insertSupervisorDefault, SupervisorID, now, now)
		return err
	}); err != nil {
		return nil, err
	}
	sup, err = readSupervisor(ctx, s)
	if err != nil {
		return nil, err
	}
	if sup == nil {
		return nil, sql.ErrNoRows
	}
	return sup, nil
}

func readSupervisor(ctx context.Context, s *db.CoreStore) (*Supervisor, error) {
	var out *Supervisor
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, selectSupervisor, SupervisorID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		out, err = scanSupervisor(rows)
		return err
	})
	return out, err
}

func SetEnv(ctx context.Context, s *db.CoreStore, botID, projectID, cwd string) error {
	now := db.Now()
	return s.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, insertSupervisorDefault, SupervisorID, now, now); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, setEnv, botID, projectID, cwd, now, SupervisorID)
		return err
	})
}

func SetStatus(ctx context.Context, s *db.CoreStore, status string, detail *string) error {
	return update(ctx, s, setStatus, status, detail, db.Now(), SupervisorID)
}

func SetStatusDetail(ctx context.Context, s *db.CoreStore, detail *string) error {
	return update(ctx, s, setStatusDetail, detail, db.Now(), SupervisorID)
}

func SetDesiredRunning(ctx context.Context, s *db.CoreStore, wanted bool) error {
	var n int64
	if err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, setDesiredRunning, boolInt(wanted), db.Now(), SupervisorID)
		return err
	}); err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("desired_running=%t matched no supervisor row (%s)", wanted, SupervisorID)
	}
	return nil
}

func SetWatchdog(ctx context.Context, s *db.CoreStore, attempts int64, nextAt *string) error {
	reset := boolInt(attempts == 0)
	return update(ctx, s, setWatchdog, attempts, nextAt, reset, reset, db.Now(), SupervisorID)
}

func MarkWatchdogGaveUp(ctx context.Context, s *db.CoreStore, why string) (bool, error) {
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, markWatchdogGaveUp, db.Now(), why, db.Now(), SupervisorID)
		return err
	})
	return n > 0, err
}

func SetLastNotify(ctx context.Context, s *db.CoreStore, at string) error {
	return update(ctx, s, setLastNotify, at, db.Now(), SupervisorID)
}

func SetPersona(ctx context.Context, s *db.CoreStore, text, source string, seedHash *string) (int64, error) {
	now := db.Now()
	if err := update(ctx, s, setPersona, text, persona.Hash(text), source, now, seedHash, now, SupervisorID); err != nil {
		return 0, err
	}
	return selectInt(ctx, s, selectPersonaVersion, SupervisorID)
}

func SeedPersonaIfEmpty(ctx context.Context, s *db.CoreStore, text string) (bool, error) {
	return SeedPersonaFrom(ctx, s, text, "embedded", text)
}

func SeedPersonaFrom(ctx context.Context, s *db.CoreStore, text, source, embedded string) (bool, error) {
	now := db.Now()
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, seedPersonaFrom, text, persona.Hash(text), source, now, persona.Hash(embedded), now, SupervisorID)
		return err
	})
	return n > 0, err
}

func SetActiveModel(ctx context.Context, s *db.CoreStore, model string, cooldownUntil *string) (int64, error) {
	if err := update(ctx, s, setActiveModel, model, cooldownUntil, db.Now(), SupervisorID); err != nil {
		return 0, err
	}
	return selectInt(ctx, s, selectGeneration, SupervisorID)
}

func BumpGeneration(ctx context.Context, s *db.CoreStore) (int64, error) {
	if err := update(ctx, s, bumpGeneration, db.Now(), SupervisorID); err != nil {
		return 0, err
	}
	return selectInt(ctx, s, selectGeneration, SupervisorID)
}

func ClearFallbackBudget(ctx context.Context, s *db.CoreStore) error {
	return update(ctx, s, clearFallbackBudget, db.Now(), SupervisorID)
}

func SetQuotaReset(ctx context.Context, s *db.CoreStore, resetAt *string) error {
	return update(ctx, s, setQuotaReset, resetAt, db.Now(), SupervisorID)
}

func SetSummary(ctx context.Context, s *db.CoreStore, summary string) (int64, error) {
	var version int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		version, err = selectIntTx(ctx, q, setSummary, summary, db.Now(), SupervisorID)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, insertHandoffNote, db.NewULID(), SupervisorID, "handoff", summary, version, db.Now()); err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, pruneHandoffNotes, SupervisorID, SupervisorID, HandoffNotesKept)
		return err
	})
	return version, err
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func update(ctx context.Context, s *db.CoreStore, stmt string, args ...any) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := exec(ctx, q, stmt, args...)
		return err
	})
}

func exec(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func selectInt(ctx context.Context, s *db.CoreStore, stmt string, args ...any) (int64, error) {
	var v int64
	err := s.Read(func(q db.CoreConn) error {
		var err error
		v, err = selectIntTx(ctx, q, stmt, args...)
		return err
	})
	return v, err
}

func selectIntTx(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, err
		}
		return 0, sql.ErrNoRows
	}
	var v int64
	if err := rows.Scan(db.StrictDests(&v)...); err != nil {
		return 0, err
	}
	return v, rows.Err()
}
