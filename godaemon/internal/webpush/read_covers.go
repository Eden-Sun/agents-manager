package webpush

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const readMarksSQL = `SELECT r.bot_id, r.read_at, r.message_id, m.rowid
           FROM bot_reads r
           LEFT JOIN messages m ON m.id = r.message_id AND m.created_at = r.read_at
            AND m.conversation_id IN (SELECT id FROM conversations WHERE bot_id = r.bot_id)`

const coversMessageSQL = "SELECT m.created_at, m.rowid FROM messages m JOIN conversations c ON c.id = m.conversation_id WHERE m.id = ? AND c.bot_id = ?"

type ReadMarksReader interface {
	Read(fn func(db.CoreConn) error) error
}

type DBReadMarks struct {
	DB ReadMarksReader
}

var _ ReadMarksChecker = DBReadMarks{}

type readMark struct {
	at, messageID string
	seq           *int64
}

func (d DBReadMarks) Covers(ctx context.Context, botID, messageID string) (bool, error) {
	var out bool
	err := d.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, readMarksSQL)
		if err != nil {
			return err
		}
		var mark *readMark
		for rows.Next() {
			var bot string
			var m readMark
			if err := rows.Scan(db.StrictDests(&bot, &m.at, &m.messageID, &m.seq)...); err != nil {
				rows.Close()
				return err
			}
			if bot == botID {
				mm := m
				mark = &mm
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if mark == nil {
			return nil
		}
		msg, err := q.QueryContext(ctx, coversMessageSQL, messageID, botID)
		if err != nil {
			return err
		}
		defer msg.Close()
		if !msg.Next() {
			return msg.Err()
		}
		var createdAt string
		var rowid int64
		if err := msg.Scan(db.StrictDests(&createdAt, &rowid)...); err != nil {
			return err
		}
		switch c := strings.Compare(mark.at, createdAt); {
		case c > 0:
			out = true
		case c < 0:
			out = false
		case mark.seq != nil:
			out = rowid <= *mark.seq
		default:
			out = messageID <= mark.messageID
		}
		return nil
	})
	return out, err
}
