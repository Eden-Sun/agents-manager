package projection

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	pendingWriteTTLSecs int64 = 7 * 24 * 3600

	sqlOpenPendingWrite = `SELECT id, payload_json FROM intents WHERE kind = 'config_write' AND subject_id = 'config.toml'
         AND status IN ('pending','running') LIMIT 1`
	sqlInsertPendingWrite = `INSERT INTO intents (id, kind, subject_id, host, payload_json, status, created_at, updated_at, expires_at)
         VALUES (?, 'config_write', 'config.toml', 'local', ?, 'pending', ?, ?, ?)`
	sqlDropPendingWrite  = "DELETE FROM intents WHERE id = ? AND kind = 'config_write' AND status IN ('pending','running')"
	sqlClosePendingWrite = `UPDATE intents SET status = ?, payload_json = '{}', last_error = COALESCE(?, last_error), updated_at = ?
         WHERE id = ? AND kind = 'config_write' AND status IN ('pending','running')`
)

type PendingRollback struct{ Cause error }

func (e *PendingRollback) Error() string {
	return fmt.Sprintf("上一次寫入 config.toml 後資料庫沒跟上，那次寫入還沒退回（%v）；這次沒有寫入，稍後重送", e.Cause)
}

func (e *PendingRollback) Unwrap() error { return e.Cause }

type pendingWrite struct {
	ID      string `json:"-"`
	Base    []byte `json:"base"`
	Written []byte `json:"written"`
}

func (s *Service) openPendingWrite(ctx context.Context) (*pendingWrite, error) {
	var out *pendingWrite
	err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlOpenPendingWrite)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var id, payload string
		if err := rows.Scan(&id, &payload); err != nil {
			return err
		}
		out = &pendingWrite{ID: id}
		if err := json.Unmarshal([]byte(payload), out); err != nil {
			out.Written = nil
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) beginPendingWrite(ctx context.Context, change config.Change) (string, error) {
	if change.Written == nil {
		return "", nil
	}
	body, err := json.Marshal(pendingWrite{Base: change.Base, Written: change.Written})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	id, now := db.NewULID(), db.Now()
	if err := s.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlInsertPendingWrite, id, string(body), now, now, db.IsoIn(pendingWriteTTLSecs))
		return err
	}); err != nil {
		return "", err
	}
	return id, nil
}

func completePendingWrite(ctx context.Context, q db.CoreConn, id string) error {
	if id == "" {
		return nil
	}
	n, err := affectedRows(q.ExecContext(ctx, sqlDropPendingWrite, id))
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("the record of this config.toml write was already closed elsewhere")
	}
	return nil
}

func (s *Service) closePendingWrite(ctx context.Context, id, status, why string) error {
	if id == "" {
		return nil
	}
	return s.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlClosePendingWrite, status, why, db.Now(), id)
		return err
	})
}

func (s *Service) settlePendingWrite(ctx context.Context) error {
	open, err := s.openPendingWrite(ctx)
	if err != nil || open == nil {
		return err
	}
	change, err := config.RebuildChange(open.Base, open.Written)
	if err == nil && change.Written == nil {
		err = errors.New("the record holds no written config.toml")
	}
	if err == nil {
		undoCtx, cancel := context.WithTimeout(ctx, rollbackTimeout)
		err = s.Config.Undo(undoCtx, change)
		cancel()
		if err == nil {
			if err := s.closePendingWrite(ctx, open.ID, "abandoned", "config.toml was rolled back to before the write whose projection failed"); err != nil {
				return &PendingRollback{Cause: err}
			}
			s.logger().Warn("把一筆投影失敗、當時退不回去的 config.toml 寫入退回了", "intent", open.ID)
			return nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			s.logger().Warn("投影失敗的 config.toml 寫入這次還是退不回去；先擋下新的寫入", "intent", open.ID, "error", err)
			return &PendingRollback{Cause: err}
		}
	}
	detail := fmt.Sprintf("一筆投影失敗的 config.toml 寫入沒辦法自動退回（%v）；config.toml 現在的內容會照常投影進資料庫，請檢查設定檔是否保留了那次回報失敗的變更", err)
	s.logger().Error(detail, "intent", open.ID)
	if cerr := s.closePendingWrite(ctx, open.ID, "failed", err.Error()); cerr != nil {
		return &PendingRollback{Cause: cerr}
	}
	if s.Owned != nil {
		s.Owned.OpsAlert(ctx, "config_write_rollback_failed", open.ID, detail)
	}
	return nil
}

func affectedRows(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
