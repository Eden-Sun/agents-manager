package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Role int

const (
	RolePatrol Role = iota
	RoleResponder
)

func (r Role) AsStr() string {
	if r == RolePatrol {
		return "patrol"
	}
	return "responder"
}

func ParseRole(s string) (Role, bool) {
	switch strings.TrimSpace(s) {
	case "patrol":
		return RolePatrol, true
	case "responder":
		return RoleResponder, true
	}
	return 0, false
}

type RoleRow struct {
	Role              string  `db:"role"`
	BotID             *string `db:"bot_id"`
	ProjectID         *string `db:"project_id"`
	Cwd               *string `db:"cwd"`
	Identity          string  `db:"identity"`
	Model             string  `db:"model"`
	Effort            string  `db:"effort"`
	DesiredRunning    int64   `db:"desired_running"`
	Status            string  `db:"status"`
	StatusDetail      *string `db:"status_detail"`
	QuotaResetAt      *string `db:"quota_reset_at"`
	WatchdogAttempts  int64   `db:"watchdog_attempts"`
	WatchdogNextAt    *string `db:"watchdog_next_at"`
	WatchdogGaveUpAt  *string `db:"watchdog_gave_up_at"`
	WatchdogLastError *string `db:"watchdog_last_error"`
	LastNotifyAt      *string `db:"last_notify_at"`
	NotifyNextAt      *string `db:"notify_next_at"`
	LastWakeAt        *string `db:"last_wake_at"`
	LastWakeReason    *string `db:"last_wake_reason"`
	Wakes             int64   `db:"wakes"`
	EventsDelivered   int64   `db:"events_delivered"`
	Duplicates        int64   `db:"duplicates"`
	Merged            int64   `db:"merged"`
	PersonaText       *string `db:"persona_text"`
	PersonaVersion    int64   `db:"persona_version"`
	PersonaHash       *string `db:"persona_hash"`
	PersonaSource     *string `db:"persona_source"`
	PersonaUpdatedAt  *string `db:"persona_updated_at"`
	PersonaSeedHash   *string `db:"persona_seed_hash"`
	WaitingSince      *string `db:"waiting_since"`
	CreatedAt         string  `db:"created_at"`
	UpdatedAt         string  `db:"updated_at"`
}

type RoleRecord struct {
	BotID        *string
	Status       string
	StatusDetail *string
	WaitingSince *string
}

func ensureRole(ctx context.Context, q db.CoreConn, role Role) error {
	now := db.Now()
	_, err := q.ExecContext(ctx, insertRoleDefault, role.AsStr(), now, now)
	return err
}

func GetRole(ctx context.Context, s *db.CoreStore, role Role) (*RoleRow, error) {
	if err := s.Write(ctx, func(q db.CoreConn) error { return ensureRole(ctx, q, role) }); err != nil {
		return nil, err
	}
	out, err := readRole(ctx, s, role)
	if err == nil && out == nil {
		err = fmt.Errorf("supervisor_roles row %s missing after insert", role.AsStr())
	}
	return out, err
}

func readRole(ctx context.Context, s *db.CoreStore, role Role) (*RoleRow, error) {
	var out *RoleRow
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, selectRole, role.AsStr())
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		out, err = scanStruct[RoleRow](rows)
		return err
	})
	return out, err
}

func withRole(ctx context.Context, s *db.CoreStore, role Role, stmt string, args ...any) error {
	if _, err := GetRole(ctx, s, role); err != nil {
		return err
	}
	return update(ctx, s, stmt, append(args, db.Now(), role.AsStr())...)
}

func SetRoleEnv(ctx context.Context, s *db.CoreStore, role Role, botID, projectID, cwd string) error {
	if _, err := GetRole(ctx, s, role); err != nil {
		return err
	}
	return update(ctx, s, setRoleEnv, botID, projectID, cwd, db.Now(), role.AsStr())
}

func SetRoleRuntime(ctx context.Context, s *db.CoreStore, role Role, identity, model, effort string) error {
	if _, err := GetRole(ctx, s, role); err != nil {
		return err
	}
	return update(ctx, s, setRoleRuntime, identity, model, effort, db.Now(), role.AsStr())
}

func SetRoleDesiredRunning(ctx context.Context, s *db.CoreStore, role Role, wanted bool) error {
	if _, err := GetRole(ctx, s, role); err != nil {
		return err
	}
	var n int64
	if err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, setRoleDesiredRunning, boolInt(wanted), db.Now(), role.AsStr())
		return err
	}); err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("desired_running=%t matched no %s role row", wanted, role.AsStr())
	}
	return nil
}

func SetRoleStatus(ctx context.Context, s *db.CoreStore, role Role, status string, detail, resetAt *string) error {
	now := db.Now()
	return update(ctx, s, setRoleStatus, status, detail, resetAt, now, status, now, role.AsStr())
}

func SetRoleStatusDetail(ctx context.Context, s *db.CoreStore, role Role, detail *string) error {
	return update(ctx, s, setRoleStatusDetail, detail, db.Now(), role.AsStr())
}

func SetRoleWatchdog(ctx context.Context, s *db.CoreStore, role Role, attempts int64, nextAt, lastError *string) error {
	clearGaveUp := boolInt(attempts == 0 && nextAt == nil)
	return update(ctx, s, setRoleWatchdog, attempts, nextAt, lastError, clearGaveUp, clearGaveUp, db.Now(), role.AsStr())
}

func MarkRoleWatchdogGaveUp(ctx context.Context, s *db.CoreStore, role Role, why string) (*string, error) {
	now := db.Now()
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = exec(ctx, q, markRoleWatchdogGaveUp, now, why, now, role.AsStr())
		return err
	})
	if err != nil || n == 0 {
		return nil, err
	}
	return &now, nil
}

func SetRoleNotifyNext(ctx context.Context, s *db.CoreStore, role Role, nextAt *string) error {
	return update(ctx, s, setRoleNotifyNext, nextAt, db.Now(), role.AsStr())
}

func RecordRoleWake(ctx context.Context, s *db.CoreStore, role Role, events int64, reason string) error {
	if _, err := GetRole(ctx, s, role); err != nil {
		return err
	}
	now := db.Now()
	return update(ctx, s, recordRoleWake, events, now, reason, now, now, role.AsStr())
}

func CountRoleDuplicate(ctx context.Context, s *db.CoreStore, role Role) error {
	return withRole(ctx, s, role, countRoleDuplicate)
}

func CountRoleMerged(ctx context.Context, s *db.CoreStore, role Role, n int64) error {
	if n == 0 {
		return nil
	}
	return withRole(ctx, s, role, countRoleMerged, n)
}

func ResponderConfigured(ctx context.Context, s *db.CoreStore) (bool, error) {
	r, err := GetRole(ctx, s, RoleResponder)
	if err != nil {
		return false, err
	}
	return r.BotID != nil, nil
}

func BotForRole(ctx context.Context, s *db.CoreStore, role Role) (*string, error) {
	if role == RolePatrol {
		sup, err := GetOrInit(ctx, s)
		if err != nil {
			return nil, err
		}
		return sup.BotID, nil
	}
	r, err := GetRole(ctx, s, RoleResponder)
	if err != nil {
		return nil, err
	}
	return r.BotID, nil
}

func RoleOfBot(ctx context.Context, s *db.CoreStore, botID string) (*Role, error) {
	sup, err := readSupervisor(ctx, s)
	if err != nil {
		return nil, err
	}
	if sup != nil && sup.BotID != nil && *sup.BotID == botID {
		r := RolePatrol
		return &r, nil
	}
	r, err := readRole(ctx, s, RoleResponder)
	if err != nil {
		return nil, err
	}
	if r != nil && r.BotID != nil && *r.BotID == botID {
		resp := RoleResponder
		return &resp, nil
	}
	return nil, nil
}

func RecordRole(ctx context.Context, s *db.CoreStore, role Role) (RoleRecord, error) {
	if role == RolePatrol {
		sup, err := GetOrInit(ctx, s)
		if err != nil {
			return RoleRecord{}, err
		}
		return RoleRecord{BotID: sup.BotID, Status: sup.Status, StatusDetail: sup.StatusDetail}, nil
	}
	r, err := GetRole(ctx, s, role)
	if err != nil {
		return RoleRecord{}, err
	}
	return RoleRecord{BotID: r.BotID, Status: r.Status, StatusDetail: r.StatusDetail, WaitingSince: r.WaitingSince}, nil
}
