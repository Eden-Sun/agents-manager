package ledger

import (
	"context"
	"database/sql"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const sqlOrphans = "SELECT " + Columns + ` FROM ledger_items li
         WHERE li.status IN ` + openSQL + ` AND li.owner_bot_id IS NOT NULL
           AND NOT EXISTS (
               SELECT 1 FROM bots b
               JOIN projects p ON p.id = b.project_id
               WHERE b.id = li.owner_bot_id
                 AND b.project_id = li.project_id
                 AND b.deleted_at IS NULL
                 AND p.deleted_at IS NULL
                 AND (
                     p.deputy_bot_id = b.id
                     OR (b.managed_by = 'user' AND b.parent_bot_id IS NULL
                         AND ((p.mode = 'expert' AND b.role = 'manager') OR p.mode = 'parent_child'))
                 )
           )
         ORDER BY li.created_at, li.id`

func ReclaimOrphanedItems(ctx context.Context, s *db.CoreStore) ([]Item, error) {
	var out []Item
	err := inTx(ctx, s, func(tx *sql.Tx) error {
		orphans, err := queryItems(ctx, tx, sqlOrphans)
		if err != nil {
			return err
		}
		now := db.Now()
		out = make([]Item, 0, len(orphans))
		for _, item := range orphans {
			version := item.Version + 1
			if _, err := tx.ExecContext(ctx, "UPDATE ledger_items SET owner_bot_id = NULL, version = ?, updated_at = ? WHERE id = ? AND version = ?", version, now, item.ID, item.Version); err != nil {
				return err
			}
			if err := record(ctx, tx, event{itemID: item.ID, projectID: item.ProjectID, actor: "daemon", action: "orphan_reclaim", fromOwner: item.OwnerBotID, fromStatus: &item.Status, toStatus: &item.Status, version: version}); err != nil {
				return err
			}
			fresh, err := one(ctx, tx, "id = ?", item.ID)
			if err != nil {
				return err
			}
			out = append(out, fresh)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

const (
	UntriagedAfterSecs int64 = 600
	EscalateAfterSecs  int64 = 1800
	MaxReminds         int64 = 5
)

const (
	sqlReminderItems  = "SELECT " + Columns + " FROM ledger_items WHERE status IN " + openSQL + " ORDER BY created_at, id"
	sqlReminderMark   = "UPDATE ledger_items SET last_reminded_version = ?, last_reminded_stage = ?, last_reminded_at = ?, last_reminded_count = ? WHERE id = ? AND version = ? AND last_reminded_count = ?"
	sqlReminderUnmark = "UPDATE ledger_items SET last_reminded_version = ?, last_reminded_stage = ?, last_reminded_at = ?, last_reminded_count = ? WHERE id = ? AND version = ? AND last_reminded_stage = ? AND last_reminded_count = ?"
)

type Reminder struct {
	ItemID      string
	ProjectID   string
	CodeNo      int64
	Title       string
	Status      string
	OwnerBotID  *string
	NextStep    string
	Version     int64
	Stage       string
	DueAt       *string
	PrevVersion *int64
	PrevStage   *string
	PrevAt      *string
	PrevCount   int64
	Count       int64
	Escalate    bool
}

func RemindBackoffSecs(count int64) int64 {
	switch {
	case count <= 1:
		return 30 * 60
	case count == 2:
		return 2 * 3600
	}
	return 6 * 3600
}

func parseTS(s *string) (rstime.Time, bool) {
	if s == nil {
		return rstime.Time{}, false
	}
	return rstime.ParseRFC3339(*s)
}

func reminderStage(ctx context.Context, q Querier, it Item, now rstime.Time) (string, error) {
	if it.Status == "untriaged" {
		created, ok := rstime.ParseRFC3339(it.CreatedAt)
		old := ok && now.SecsSince(created) >= UntriagedAfterSecs
		turnDone := true
		if it.SourceTurnID != nil {
			var status string
			found, err := queryOne(ctx, q, "SELECT status FROM turns WHERE id = ?", []any{*it.SourceTurnID}, db.StrictDests(&status)...)
			if err != nil {
				return "", err
			}
			turnDone = !found || status == "completed" || status == "completed_fallback" || status == "failed"
		}
		if old && turnDone {
			return "untriaged", nil
		}
		return "", nil
	}
	if due, ok := parseTS(it.DueAt); ok && due.Compare(now) <= 0 {
		return "due", nil
	}
	if it.OwnerBotID == nil {
		return "orphaned", nil
	}
	return "", nil
}

func DueReminders(ctx context.Context, q Querier, at time.Time) ([]Reminder, error) {
	rows, err := queryItems(ctx, q, sqlReminderItems)
	if err != nil {
		return nil, err
	}
	now := rstime.Time{Instant: at}
	var out []Reminder
	for _, it := range rows {
		stage, err := reminderStage(ctx, q, it, now)
		if err != nil {
			return nil, err
		}
		if stage == "" {
			continue
		}
		same := it.LastRemindedVer != nil && *it.LastRemindedVer == it.Version && it.LastRemindedStage != nil && *it.LastRemindedStage == stage
		var sent int64
		if same {
			sent = max(it.LastRemindedCount, 1)
		}
		if sent > MaxReminds {
			continue
		}
		if same {
			if last, ok := parseTS(it.LastRemindedAt); ok && now.SecsSince(last) < RemindBackoffSecs(sent) {
				continue
			}
		}
		out = append(out, Reminder{
			ItemID: it.ID, ProjectID: it.ProjectID, CodeNo: it.CodeNo, Title: it.Title, Status: it.Status, OwnerBotID: it.OwnerBotID,
			NextStep: it.NextStep, Version: it.Version, Stage: stage, DueAt: it.DueAt,
			PrevVersion: it.LastRemindedVer, PrevStage: it.LastRemindedStage, PrevAt: it.LastRemindedAt, PrevCount: it.LastRemindedCount,
			Count: sent + 1, Escalate: sent >= MaxReminds,
		})
	}
	return out, nil
}

func MarkReminded(ctx context.Context, s *db.CoreStore, r Reminder) (bool, error) {
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlReminderMark, r.Version, r.Stage, db.Now(), r.Count, r.ItemID, r.Version, r.PrevCount)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return err == nil && n == 1, err
}

func UnmarkReminded(ctx context.Context, s *db.CoreStore, r Reminder) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlReminderUnmark, r.PrevVersion, r.PrevStage, r.PrevAt, r.PrevCount, r.ItemID, r.Version, r.Stage, r.Count)
		return err
	})
}
