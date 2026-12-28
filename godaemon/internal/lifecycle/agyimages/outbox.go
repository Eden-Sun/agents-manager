package agyimages

import (
	"context"
	"errors"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

func ExtOfMime(mime string) string {
	switch mime {
	case "image/jpeg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/gif":
		return "gif"
	}
	return "webp"
}

func outboxCutoff(now int64) string {
	return rfc3339Millis(time.Unix(now-RetentionSecs, 0))
}

func OutboxEntries(ctx context.Context, q db.CoreConn, botID string, now int64) ([]map[string]any, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT i.sha256, i.size, i.created_at, a.mime FROM agy_images i JOIN attachments a ON a.id = i.attachment_id
		 WHERE i.bot_id = ? AND a.local_path <> '' AND i.created_at >= ? ORDER BY i.created_at DESC LIMIT ?`,
		botID, outboxCutoff(now), outbox.MaxEntries)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var sha, created, mime string
		var size int64
		if err := rows.Scan(db.StrictDests(&sha, &size, &created, &mime)...); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339, created)
		if err != nil {
			continue
		}
		modified := uint64(max(at.Unix(), 0))
		expires := modified + RetentionSecs
		remaining := uint64(0)
		if expires > uint64(max(now, 0)) {
			remaining = expires - uint64(max(now, 0))
		}
		out = append(out, map[string]any{
			"name":           outbox.AgyOutboxPrefix + sha + "." + ExtOfMime(mime),
			"size":           size,
			"modified":       modified,
			"landed":         modified,
			"expires_at":     expires,
			"remaining_secs": remaining,
			"source":         "agy",
		})
	}
	return out, rows.Err()
}

type OutboxImage struct {
	Path, Mime, Name string
}

func OutboxFile(ctx context.Context, q db.CoreConn, botID, sha, ext string, now int64) (OutboxImage, bool, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT a.local_path, a.mime FROM agy_images i JOIN attachments a ON a.id = i.attachment_id
		 WHERE i.bot_id = ? AND i.sha256 = ? AND a.local_path <> '' AND i.created_at >= ?`,
		botID, sha, outboxCutoff(now))
	if err != nil {
		return OutboxImage{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return OutboxImage{}, false, rows.Err()
	}
	var img OutboxImage
	if err := rows.Scan(db.StrictDests(&img.Path, &img.Mime)...); err != nil {
		return OutboxImage{}, false, err
	}
	if ExtOfMime(img.Mime) != ext {
		return OutboxImage{}, false, nil
	}
	img.Name = sha + "." + ext
	return img, true, nil
}

type OutboxRow struct {
	AttachmentID, LocalPath string
}

var ErrOutboxImageGone = errors.New("agy image not in this bot's outbox")

func OutboxRowFor(ctx context.Context, q db.CoreConn, botID, sha, ext string) (OutboxRow, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT a.id, a.local_path, a.mime FROM agy_images i JOIN attachments a ON a.id = i.attachment_id
		 WHERE i.bot_id = ? AND i.sha256 = ? AND a.bot_id = i.bot_id`,
		botID, sha)
	if err != nil {
		return OutboxRow{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return OutboxRow{}, err
		}
		return OutboxRow{}, ErrOutboxImageGone
	}
	var row OutboxRow
	var mime string
	if err := rows.Scan(db.StrictDests(&row.AttachmentID, &row.LocalPath, &mime)...); err != nil {
		return OutboxRow{}, err
	}
	if ExtOfMime(mime) != ext {
		return OutboxRow{}, ErrOutboxImageGone
	}
	return row, nil
}

func ClearLocalPath(ctx context.Context, q db.CoreConn, attachmentID string) error {
	_, err := q.ExecContext(ctx, `UPDATE attachments SET local_path = '' WHERE id = ?`, attachmentID)
	return err
}
