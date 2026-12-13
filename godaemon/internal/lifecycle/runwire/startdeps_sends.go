package runwire

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/delivertext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

const sqlReadyAttachment = `SELECT a.id, a.name, a.mime, a.size, a.agent_path FROM attachments a
             JOIN bots b ON b.id = a.bot_id
             WHERE a.id = ? AND b.project_id = ? AND a.state = 'ready'`

type StartingSends struct {
	Store     *db.CoreStore
	Ingest    func() func(ctx context.Context, relay start.Relay, bot ports.BotID, msgID, turnID, text string)
	AgyImages func() func(ctx context.Context, bot ports.BotID, turn ports.TurnID, conv string) error
	Wake      func() func(ctx context.Context, guard ports.BotLockGuard, why string) (bool, error)
}

var _ start.Sends = StartingSends{}

func readyAttachment(ctx context.Context, q db.CoreConn, id, project string) (start.Attachment, error) {
	rows, err := q.QueryContext(ctx, sqlReadyAttachment, id, project)
	if err != nil {
		return start.Attachment{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return start.Attachment{}, err
		}
		return start.Attachment{}, fmt.Errorf("unknown attachment `%s`", id)
	}
	var a start.Attachment
	if err := rows.Scan(db.StrictDests(&a.ID, &a.Name, &a.Mime, &a.Size, &a.Path)...); err != nil {
		return start.Attachment{}, err
	}
	return a, rows.Err()
}

func (s StartingSends) ResolveAttachments(ctx context.Context, botID ports.BotID, ids []string) ([]start.Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	bot, err := fetchRow[db.Bot](ctx, s.Store, botID)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, errors.New("no such bot")
	}
	out := make([]start.Attachment, 0, len(ids))
	err = s.Store.Write(ctx, func(q db.CoreConn) error {
		out = out[:0]
		for _, id := range ids {
			a, err := readyAttachment(ctx, q, id, bot.ProjectID)
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, "UPDATE attachments SET created_at = ? WHERE id = ? AND message_id IS NULL", db.Now(), a.ID); err != nil {
				slog.Debug("attachment age not refreshed", "attachment", a.ID, "error", err)
			}
			out = append(out, a)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (StartingSends) DeliverText(text string, files []start.Attachment) string {
	items := make([]delivertext.File, len(files))
	for i, f := range files {
		items[i] = delivertext.File{Mime: f.Mime, Path: f.Path}
	}
	return delivertext.Attached(text, items)
}

type boundAttachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
	Path string `json:"path"`
}

func oneRow(res sql.Result, err error, missing string) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New(missing)
	}
	return nil
}

func (StartingSends) BindAttachmentsTx(ctx context.Context, q db.CoreConn, msgID string, files []start.Attachment) error {
	if len(files) == 0 {
		return nil
	}
	items := make([]boundAttachment, len(files))
	for i, f := range files {
		items[i] = boundAttachment(f)
	}
	payload, err := serdejson.Marshal(items)
	if err != nil {
		return err
	}
	res, err := q.ExecContext(ctx, "UPDATE messages SET attachments_json = ? WHERE id = ?", string(payload), msgID)
	if err := oneRow(res, err, fmt.Sprintf("message `%s` does not exist", msgID)); err != nil {
		return err
	}
	for _, f := range files {
		res, err := q.ExecContext(ctx, "UPDATE attachments SET message_id = ? WHERE id = ? AND state = 'ready'", msgID, f.ID)
		if err := oneRow(res, err, fmt.Sprintf("attachment `%s` is missing or not ready", f.ID)); err != nil {
			return err
		}
	}
	return nil
}

func (s StartingSends) ResolveShareToken(ctx context.Context, token string) (*string, error) {
	return sharecore.ResolveShare(ctx, s.Store, token)
}

func (s StartingSends) TouchShare(ctx context.Context, bot ports.BotID) {
	sharecore.TouchShare(ctx, s.Store, bot)
}

func (s StartingSends) IngestUserPrompt(ctx context.Context, relay start.Relay, bot ports.BotID, msgID, turnID, text string) {
	if ingest := s.Ingest(); ingest != nil {
		ingest(ctx, relay, bot, msgID, turnID, text)
		return
	}
	slog.Warn("ledger ingest is not wired", "bot", bot, "message", msgID)
}

func (s StartingSends) AgyImagesBegin(ctx context.Context, bot ports.BotID, turnID, conv string) error {
	if begin := s.AgyImages(); begin != nil {
		return begin(ctx, bot, turnID, conv)
	}
	return notWired("agy 圖片收集")
}

type heldBot struct{ bot ports.BotID }

func (g heldBot) BotID() ports.BotID { return g.bot }
func (heldBot) Held() bool           { return true }
func (heldBot) Unlock()              {}

func (s StartingSends) IdleSleepWakeLocked(ctx context.Context, bot ports.BotID, why string) (bool, error) {
	if wake := s.Wake(); wake != nil {
		return wake(ctx, heldBot{bot: bot}, why)
	}
	return false, notWired("閒置喚醒")
}
