package ledger

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keepwarm"
)

const (
	sqlIngestInsert = `INSERT INTO ledger_items (id, project_id, code_no, source_message_id, source_turn_id, ordinal, title, status, accountable_role, owner_bot_id, version, created_at, updated_at)
         VALUES (?, ?, ?, ?, ?, 0, ?, 'untriaged', ?, ?, 1, ?, ?)
         ON CONFLICT(project_id, source_message_id, ordinal) WHERE source_message_id IS NOT NULL DO NOTHING`
	sqlLiveBotProject      = "SELECT project_id FROM bots WHERE id = ? AND deleted_at IS NULL"
	sqlTurnClientRequestID = "SELECT client_request_id FROM turns WHERE id = ?"
)

var errAlreadyIngested = errors.New("ledger: the message is already in the ledger")

func IngestUserMessage(ctx context.Context, s *db.CoreStore, projectID, ownerBotID, messageID string, turnID *string, rawText string) (*Item, error) {
	var item Item
	err := inTx(ctx, s, func(tx *sql.Tx) error {
		var code int64
		if err := tx.QueryRowContext(ctx, sqlNextCode, projectID).Scan(db.StrictDests(&code)...); err != nil {
			return err
		}
		id, now := db.NewULID(), db.Now()
		res, err := tx.ExecContext(ctx, sqlIngestInsert, id, projectID, code, messageID, turnID, titleFrom(rawText), accountableRole, ownerBotID, now, now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return errAlreadyIngested
		}
		if err := record(ctx, tx, event{itemID: id, projectID: projectID, actor: "daemon", action: "ingest", toOwner: &ownerBotID, toStatus: str("untriaged"), version: 1}); err != nil {
			return err
		}
		item, err = one(ctx, tx, "id = ?", id)
		return err
	})
	if errors.Is(err, errAlreadyIngested) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func IngestIfManagementMessage(ctx context.Context, s *db.CoreStore, botID, messageID string, turnID *string, text string) (*Item, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == keepwarm.KeepWarmText || strings.HasPrefix(trimmed, "/compact") {
		return nil, nil
	}
	var projectID string
	var entry bool
	var keepWarmTurn bool
	if err := s.Read(func(q db.CoreConn) error {
		if turnID != nil {
			var crid *string
			if _, err := queryOne(ctx, q, sqlTurnClientRequestID, []any{*turnID}, db.StrictDests(&crid)...); err != nil {
				return err
			}
			keepWarmTurn = crid != nil && db.IsKeepWarmCrid(*crid)
		}
		if keepWarmTurn {
			return nil
		}
		found, err := queryOne(ctx, q, sqlLiveBotProject, []any{botID}, db.StrictDests(&projectID)...)
		if err != nil || !found {
			return err
		}
		entry, err = IsProjectManagementActor(ctx, q, projectID, botID)
		return err
	}); err != nil || keepWarmTurn || !entry {
		return nil, err
	}
	return IngestUserMessage(ctx, s, projectID, botID, messageID, turnID, text)
}
