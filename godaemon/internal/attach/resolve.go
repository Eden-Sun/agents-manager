package attach

import (
	"context"
	"errors"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	resolveSQL = `SELECT a.id, a.name, a.mime, a.size, a.agent_path FROM attachments a
             JOIN bots b ON b.id = a.bot_id
             WHERE a.id = ? AND b.project_id = ? AND a.state = 'ready'`
	touchSQL = "UPDATE attachments SET created_at = ? WHERE id = ? AND message_id IS NULL"
)

type Attachment struct {
	ID   string
	Name string
	Mime string
	Size int64
	Path string
}

var ErrNoSuchBot = errors.New("no such bot")

func Resolve(ctx context.Context, s *db.CoreStore, botID string, ids []string) ([]Attachment, error) {
	if len(ids) == 0 {
		return []Attachment{}, nil
	}
	var bot *db.Bot
	if err := s.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	}); err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, ErrNoSuchBot
	}
	var out []Attachment
	err := s.Write(ctx, func(q db.CoreConn) error {
		out = out[:0]
		for _, id := range ids {
			rows, err := q.QueryContext(ctx, resolveSQL, id, bot.ProjectID)
			if err != nil {
				return err
			}
			var a Attachment
			found := rows.Next()
			if found {
				err = rows.Scan(db.StrictDests(&a.ID, &a.Name, &a.Mime, &a.Size, &a.Path)...)
			}
			if cerr := rows.Close(); err == nil {
				err = cerr
			}
			if err == nil && !found {
				err = rows.Err()
			}
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("unknown attachment `%s`", id)
			}
			_, _ = q.ExecContext(ctx, touchSQL, db.Now(), a.ID)
			out = append(out, a)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
