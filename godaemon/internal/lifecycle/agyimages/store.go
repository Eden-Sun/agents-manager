package agyimages

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	MaxPerTurn     = 8
	MaxBytes       = 10 * 1024 * 1024
	RemoteFetchCap = 16
	RetentionSecs  = outbox.TTLSecs
	BotCapBytes    = 200 * 1024 * 1024
	GiveUpSecs     = 2 * 24 * 3600
	QuotaBanner    = "image generation quota exceeded"
	CollectEvery   = 5 * time.Second
	SweepEvery     = 300 * time.Second
	SweepDelay     = 60 * time.Second
	DueBatch       = 20
)

type Mark struct {
	TurnID    string
	BotID     string
	Host      string
	SessionID *string
	Before    Snapshot
	HasBefore bool
	Attempts  int64
	CreatedAt string
}

type Stored struct {
	BotID        string `json:"bot_id"`
	SHA256       string `json:"sha256"`
	AttachmentID string `json:"attachment_id"`
	LocalPath    string `json:"local_path"`
	Size         int64  `json:"size"`
}

type Collected struct {
	Images     []Found
	TooLarge   int
	OverLimit  int
	Unreadable int
}

func MarkOpen(ctx context.Context, q db.CoreConn, turnID, botID, host, conversationID string, sessionID *string, before Snapshot, hasBefore bool, now string) error {
	var beforeJSON any
	if hasBefore {
		b, err := serdejson.MarshalString(before.Sorted())
		if err != nil {
			b = ""
		}
		beforeJSON = b
	}
	_, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO agy_image_marks (turn_id, bot_id, host, conversation_id, session_id, before_json, state, attempts, created_at)
         VALUES (?,?,?,?,?,?,'open',0,?)`, turnID, botID, host, conversationID, sessionID, beforeJSON, now)
	return err
}

func DueMarks(ctx context.Context, q db.CoreConn, now string, limit int64) ([]Mark, error) {
	rows, err := q.QueryContext(ctx, `SELECT m.turn_id, m.bot_id, m.host, m.session_id, m.before_json, m.attempts, m.created_at
         FROM agy_image_marks m JOIN turns t ON t.id = m.turn_id
         WHERE m.state = 'open' AND (m.next_at IS NULL OR m.next_at <= ?) AND t.status NOT IN ('queued','in_flight')
         ORDER BY m.created_at LIMIT ?`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mark
	for rows.Next() {
		var m Mark
		var sid, before sql.NullString
		if err := rows.Scan(db.StrictDests(&m.TurnID, &m.BotID, &m.Host, &sid, &before, &m.Attempts, &m.CreatedAt)...); err != nil {
			return nil, err
		}
		if sid.Valid {
			s := sid.String
			m.SessionID = &s
		}
		if before.Valid {
			var v []string
			if json.Unmarshal([]byte(before.String), &v) == nil {
				m.Before, m.HasBefore = Snapshot{}, true
				for _, p := range v {
					m.Before[p] = struct{}{}
				}
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func FinishMark(ctx context.Context, q db.CoreConn, turnID, state string) error {
	_, err := q.ExecContext(ctx, "UPDATE agy_image_marks SET state = ? WHERE turn_id = ?", state, turnID)
	return err
}

func DeferMark(ctx context.Context, q db.CoreConn, turnID, nextAt string) error {
	_, err := q.ExecContext(ctx, "UPDATE agy_image_marks SET attempts = attempts + 1, next_at = ? WHERE turn_id = ?", nextAt, turnID)
	return err
}

func GiveUpStaleMarks(ctx context.Context, q db.CoreConn, cutoff string) (int64, error) {
	r, err := q.ExecContext(ctx, "UPDATE agy_image_marks SET state = 'skipped' WHERE state = 'open' AND created_at < ?", cutoff)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

func KnownHashes(ctx context.Context, q db.CoreConn, botID string) (map[string]struct{}, error) {
	rows, err := q.QueryContext(ctx, "SELECT sha256 FROM agy_images WHERE bot_id = ?", botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var s string
		if err := rows.Scan(db.StrictDests(&s)...); err != nil {
			return nil, err
		}
		out[s] = struct{}{}
	}
	return out, rows.Err()
}

func scanStored(rows *sql.Rows) ([]Stored, error) {
	defer rows.Close()
	var out []Stored
	for rows.Next() {
		var s Stored
		if err := rows.Scan(db.StrictDests(&s.BotID, &s.SHA256, &s.AttachmentID, &s.LocalPath, &s.Size)...); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func Expired(ctx context.Context, q db.CoreConn, cutoff string) ([]Stored, error) {
	rows, err := q.QueryContext(ctx, `SELECT i.bot_id, i.sha256, i.attachment_id, a.local_path, i.size FROM agy_images i JOIN attachments a ON a.id = i.attachment_id
         WHERE a.local_path <> '' AND i.created_at < ? ORDER BY i.created_at, i.sha256`, cutoff)
	if err != nil {
		return nil, err
	}
	return scanStored(rows)
}

func OverCap(ctx context.Context, q db.CoreConn, botID string, limit int64) ([]Stored, error) {
	rows, err := q.QueryContext(ctx, `SELECT i.bot_id, i.sha256, i.attachment_id, a.local_path, i.size FROM agy_images i JOIN attachments a ON a.id = i.attachment_id
         WHERE i.bot_id = ? AND a.local_path <> '' ORDER BY i.created_at, i.sha256`, botID)
	if err != nil {
		return nil, err
	}
	all, err := scanStored(rows)
	if err != nil {
		return nil, err
	}
	var total int64
	for _, s := range all {
		total += s.Size
	}
	var out []Stored
	for _, s := range all {
		if total <= limit {
			break
		}
		total -= s.Size
		out = append(out, s)
	}
	return out, nil
}

func BotsWithImages(ctx context.Context, q db.CoreConn) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT DISTINCT bot_id FROM agy_images")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(db.StrictDests(&s)...); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func DropRows(ctx context.Context, q db.CoreConn, gone []Stored) error {
	for _, s := range gone {
		if _, err := q.ExecContext(ctx, `DELETE FROM agy_images WHERE bot_id = ? AND sha256 = ? AND attachment_id = ?
             AND EXISTS (SELECT 1 FROM attachments WHERE id = ? AND local_path <> '')`, s.BotID, s.SHA256, s.AttachmentID, s.AttachmentID); err != nil {
			return err
		}
	}
	return nil
}

func PurgeExpiredCleared(ctx context.Context, q db.CoreConn, cutoff string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM agy_images WHERE created_at < ?
         AND EXISTS (SELECT 1 FROM attachments WHERE id = agy_images.attachment_id AND local_path = '')`, cutoff)
	return err
}

func NotesFor(c Collected, quota *string) []string {
	var out []string
	if len(c.Images) > 0 {
		out = append(out, fmt.Sprintf("這回合產出 %d 張圖。", len(c.Images)))
	}
	if c.TooLarge > 0 {
		out = append(out, fmt.Sprintf("%d 張圖超過 10 MB，沒有收進來。", c.TooLarge))
	}
	if c.OverLimit > 0 {
		out = append(out, fmt.Sprintf("每回合最多收 %d 張，另外 %d 張沒有收進來。", MaxPerTurn, c.OverLimit))
	}
	if quota != nil {
		reset := ""
		if *quota != "" {
			reset = "（" + *quota + "）"
		}
		out = append(out, "產圖額度已用盡"+reset+"，這回合沒有產出圖片。產圖額度與文字額度分開計算，不影響這顆 bot 的文字回合。")
	}
	return out
}

func rfc3339Millis(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

type Collector func(ctx context.Context, m Mark) (string, error)

func CollectDue(ctx context.Context, q db.CoreConn, clock func() time.Time, collect Collector) {
	marks, err := DueMarks(ctx, q, rfc3339Millis(clock()), DueBatch)
	if err != nil {
		slog.Warn("agy images: due marks unreadable", "error", err)
		return
	}
	for _, m := range marks {
		state, err := collect(ctx, m)
		if err == nil {
			if err := FinishMark(ctx, q, m.TurnID, state); err != nil {
				slog.Warn("agy images: mark not closed", "turn", m.TurnID, "error", err)
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		slog.Debug("agy images: collection deferred", "turn", m.TurnID, "error", err)
		now := clock()
		shift := m.Attempts
		if shift > 6 {
			shift = 6
		}
		next := now.Add(time.Duration(30<<shift) * time.Second)
		var res error
		if t, perr := time.Parse(time.RFC3339Nano, m.CreatedAt); perr == nil && int64(now.Sub(t)/time.Second) > GiveUpSecs {
			res = FinishMark(ctx, q, m.TurnID, "skipped")
		} else {
			res = DeferMark(ctx, q, m.TurnID, rfc3339Millis(next))
		}
		if res != nil {
			slog.Warn("agy images: mark not updated", "turn", m.TurnID, "error", res)
		}
	}
}

func Sweep(ctx context.Context, q db.CoreConn, now time.Time, remove func(ctx context.Context, path string) error) {
	cutoff := func(secs int64) string { return rfc3339Millis(now.Add(-time.Duration(secs) * time.Second)) }
	gone, err := Expired(ctx, q, cutoff(RetentionSecs))
	if err != nil {
		slog.Warn("agy images: expiry check failed", "error", err)
		return
	}
	if bots, err := BotsWithImages(ctx, q); err == nil {
		for _, b := range bots {
			v, err := OverCap(ctx, q, b, BotCapBytes)
			if err != nil {
				slog.Warn("agy images: cap check failed", "bot", b, "error", err)
				continue
			}
			gone = append(gone, v...)
		}
	}
	sort.SliceStable(gone, func(i, j int) bool {
		if gone[i].BotID != gone[j].BotID {
			return gone[i].BotID < gone[j].BotID
		}
		return gone[i].SHA256 < gone[j].SHA256
	})
	dedup := gone[:0]
	for i, s := range gone {
		if i > 0 && s.BotID == gone[i-1].BotID && s.SHA256 == gone[i-1].SHA256 {
			continue
		}
		dedup = append(dedup, s)
	}
	gone = dedup[:0]
	for _, s := range dedup {
		if err := remove(ctx, s.LocalPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("agy images: could not remove an expired image", "path", s.LocalPath, "error", err)
			continue
		}
		gone = append(gone, s)
	}
	if err := DropRows(ctx, q, gone); err != nil {
		slog.Warn("agy images: expired rows not dropped", "error", err)
	}
	if err := PurgeExpiredCleared(ctx, q, cutoff(RetentionSecs)); err != nil {
		slog.Warn("agy images: expired cleared rows not dropped", "error", err)
	}
	if _, err := GiveUpStaleMarks(ctx, q, cutoff(GiveUpSecs)); err != nil {
		slog.Warn("agy images: stale marks not closed", "error", err)
	}
}
