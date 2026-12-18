package store

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const ExpirePendingAfterSecs int64 = 24 * 3600

var expirePendingSQL = `UPDATE supervisor_inbox SET state='handled', acked_by='daemon', updated_at=?
          WHERE supervisor_id=? AND state='pending' AND kind != 'approval_requested' AND ` + tsSQL("updated_at") + ` <= ?`

func ExpireStalePending(ctx context.Context, s *db.CoreStore, olderThanSecs int64) (int64, error) {
	cutoff := db.IsoIn(-olderThanSecs)
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = execRows(ctx, q, expirePendingSQL, db.Now(), SupervisorID, cutoff)
		return err
	})
	return n, err
}
