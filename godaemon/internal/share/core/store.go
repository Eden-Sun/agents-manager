package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	ProfileRestricted = "restricted"
	ProfileTrusted    = "trusted"
	TokenLen          = 43
)

type KeepPending struct {
	Host     string
	BotID    string
	Seq      int64
	Attempts int64
}

type ShareRow struct {
	TokenHint  string
	CreatedAt  string
	LastUsedAt *string
	Token      *string
	AllowEmbed bool
}

type SetShareOutcome struct {
	Token      *string
	Changed    bool
	AllowEmbed bool
}

var RacePoint func(point, botID string)

func raceHit(point, botID string) {
	if RacePoint != nil {
		RacePoint(point, botID)
	}
}

func queryEach(ctx context.Context, q db.CoreConn, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func queryOne(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(dest...); err != nil {
		return false, err
	}
	return true, rows.Err()
}

func execRows(ctx context.Context, q db.CoreConn, query string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func scalarBool(ctx context.Context, q db.CoreConn, query string, args ...any) (bool, error) {
	var v int64
	ok, err := queryOne(ctx, q, query, args, &v)
	if err != nil || !ok {
		return false, err
	}
	return v != 0, nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

const sharedBotLive = "JOIN bots b ON b.id = r.bot_id AND b.deleted_at IS NULL JOIN projects p ON p.id = b.project_id AND p.deleted_at IS NULL"

func RestrictedWorkspace(ctx context.Context, s *db.CoreStore, botID string) (*string, error) {
	var out *string
	err := s.Read(func(q db.CoreConn) error {
		v, err := db.CagedWorkspace(ctx, q, botID)
		out = v
		return err
	})
	return out, err
}

func Profiles(ctx context.Context, s *db.CoreStore) (map[string]string, error) {
	out := map[string]string{}
	err := s.Read(func(q db.CoreConn) error {
		return queryEach(ctx, q, "SELECT bot_id, profile FROM shared_bots", nil, func(r *sql.Rows) error {
			var id, profile string
			if err := r.Scan(&id, &profile); err != nil {
				return err
			}
			out[id] = profile
			return nil
		})
	})
	return out, err
}

func MarkReplyVisible(ctx context.Context, s *db.CoreStore, messageID string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, "INSERT OR IGNORE INTO share_reply_visible (message_id, created_at) VALUES (?,?)", messageID, db.Now())
		return err
	})
}

func SharedIDs(ctx context.Context, s *db.CoreStore) (map[string]bool, error) {
	out := map[string]bool{}
	err := s.Read(func(q db.CoreConn) error {
		return queryEach(ctx, q, "SELECT bot_id FROM bot_shares", nil, func(r *sql.Rows) error {
			var id string
			if err := r.Scan(&id); err != nil {
				return err
			}
			out[id] = true
			return nil
		})
	})
	return out, err
}

func InsertShareBot(ctx context.Context, s *db.CoreStore, botID, profile, workspace string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, "INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES (?,?,?,?)", botID, profile, workspace, db.Now())
		return err
	})
}

func DeleteRestricted(ctx context.Context, s *db.CoreStore, botID string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		if _, err := execRows(ctx, q, "DELETE FROM shared_bots WHERE bot_id = ?", botID); err != nil {
			return err
		}
		_, err := execRows(ctx, q, "DELETE FROM bot_shares WHERE bot_id = ?", botID)
		return err
	})
}

func QueueKeep(ctx context.Context, s *db.CoreStore, host, botID string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, `INSERT INTO share_keep_pending (host, bot_id, seq, attempts, last_error, updated_at) VALUES (?,?,1,0,NULL,?)
         ON CONFLICT (host, bot_id) DO UPDATE SET seq = seq + 1, attempts = 0, updated_at = excluded.updated_at`, host, botID, db.Now())
		return err
	})
}

func PendingKeeps(ctx context.Context, s *db.CoreStore) ([]KeepPending, error) {
	var out []KeepPending
	err := s.Read(func(q db.CoreConn) error {
		return queryEach(ctx, q, "SELECT host, bot_id, seq, attempts FROM share_keep_pending ORDER BY updated_at", nil, func(r *sql.Rows) error {
			var k KeepPending
			if err := r.Scan(&k.Host, &k.BotID, &k.Seq, &k.Attempts); err != nil {
				return err
			}
			out = append(out, k)
			return nil
		})
	})
	return out, err
}

func SettleKeep(ctx context.Context, s *db.CoreStore, host, botID string, seq int64) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, "DELETE FROM share_keep_pending WHERE host = ? AND bot_id = ? AND seq = ?", host, botID, seq)
		return err
	})
}

func ForgetKeep(ctx context.Context, s *db.CoreStore, host, botID string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, "DELETE FROM share_keep_pending WHERE host = ? AND bot_id = ?", host, botID)
		return err
	})
}

func NoteKeepFailure(ctx context.Context, s *db.CoreStore, host, botID string, seq int64, errText string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, "UPDATE share_keep_pending SET attempts = attempts + 1, last_error = ? WHERE host = ? AND bot_id = ? AND seq = ?", errText, host, botID, seq)
		return err
	})
}

func HostOfBot(ctx context.Context, s *db.CoreStore, botID string) (*string, error) {
	var host string
	var out *string
	err := s.Read(func(q db.CoreConn) error {
		ok, err := queryOne(ctx, q, "SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?", []any{botID}, &host)
		if err != nil || !ok {
			return err
		}
		out = &host
		return nil
	})
	return out, err
}

func IsActiveShare(ctx context.Context, s *db.CoreStore, botID string) (bool, error) {
	var out bool
	err := s.Read(func(q db.CoreConn) error {
		v, err := scalarBool(ctx, q, "SELECT EXISTS(SELECT 1 FROM shared_bots r "+sharedBotLive+" WHERE r.bot_id = ?)", botID)
		out = v
		return err
	})
	return out, err
}

func Share(ctx context.Context, s *db.CoreStore, botID string) (*ShareRow, error) {
	var out *ShareRow
	err := s.Read(func(q db.CoreConn) error {
		var row ShareRow
		var allow int64
		ok, err := queryOne(ctx, q, "SELECT token_hint, created_at, last_used_at, token, allow_embed FROM bot_shares WHERE bot_id = ?", []any{botID},
			&row.TokenHint, &row.CreatedAt, &row.LastUsedAt, &row.Token, &allow)
		if err != nil || !ok {
			return err
		}
		row.AllowEmbed = allow != 0
		out = &row
		return nil
	})
	return out, err
}

func IsTrusted(ctx context.Context, s *db.CoreStore, botID string) (bool, error) {
	var out bool
	err := s.Read(func(q db.CoreConn) error {
		v, err := scalarBool(ctx, q, "SELECT EXISTS(SELECT 1 FROM shared_bots WHERE bot_id = ? AND profile = 'trusted')", botID)
		out = v
		return err
	})
	return out, err
}

func SetAllowEmbed(ctx context.Context, s *db.CoreStore, botID string, allow bool) (bool, error) {
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		v, err := execRows(ctx, q, "UPDATE bot_shares SET allow_embed = ? WHERE bot_id = ?", boolInt(allow), botID)
		n = v
		return err
	})
	return n == 1, err
}

func EmbedAllowed(ctx context.Context, s *db.CoreStore, token string) (bool, error) {
	if !TokenShapeOK(token) {
		return false, nil
	}
	want := TokenHash(token)
	var have string
	var allow int64
	var out bool
	err := s.Read(func(q db.CoreConn) error {
		ok, err := queryOne(ctx, q, `SELECT s.token_hash, s.allow_embed FROM bot_shares s
           JOIN shared_bots r ON r.bot_id = s.bot_id AND r.profile = 'trusted'
           JOIN bots b ON b.id = s.bot_id AND b.deleted_at IS NULL
           JOIN projects p ON p.id = b.project_id AND p.deleted_at IS NULL
          WHERE s.token_hash = ?`, []any{want}, &have, &allow)
		if err != nil || !ok {
			return err
		}
		out = allow != 0 && subtle.ConstantTimeCompare([]byte(have), []byte(want)) == 1
		return nil
	})
	return out, err
}

func NewToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func TokenShapeOK(token string) bool {
	if len(token) != TokenLen {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !(isASCIIAlnum(c) || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func tokenHint(token string) string {
	start := len(token) - 4
	if start < 0 {
		start = 0
	}
	return "…" + token[start:]
}

func SetShareEnabled(ctx context.Context, s *db.CoreStore, botID string, allowEmbed *bool) (SetShareOutcome, error) {
	var out SetShareOutcome
	err := s.Write(ctx, func(q db.CoreConn) error {
		var oldAllow int64
		existed, err := queryOne(ctx, q, "SELECT allow_embed FROM bot_shares WHERE bot_id = ?", []any{botID}, &oldAllow)
		if err != nil {
			return err
		}
		raceHit("share_enable_after_read", botID)

		if !existed {
			token, err := NewToken()
			if err != nil {
				return err
			}
			done, err := execRows(ctx, q, `INSERT OR IGNORE INTO bot_shares (bot_id, token_hash, token_hint, created_at, token)
                 SELECT ?,?,?,?,? WHERE EXISTS (
                   SELECT 1 FROM shared_bots r `+sharedBotLive+` WHERE r.bot_id = ?
                 )`, botID, TokenHash(token), tokenHint(token), db.Now(), token, botID)
			if err != nil {
				return err
			}
			if done != 1 {
				out = SetShareOutcome{}
				return nil
			}
			var allow bool
			if allowEmbed != nil {
				allow = *allowEmbed
				if _, err := execRows(ctx, q, "UPDATE bot_shares SET allow_embed = ? WHERE bot_id = ?", boolInt(allow), botID); err != nil {
					return err
				}
			}
			out = SetShareOutcome{Token: &token, Changed: true, AllowEmbed: allow}
			return nil
		}

		if allowEmbed != nil && *allowEmbed != (oldAllow != 0) {
			if _, err := execRows(ctx, q, "UPDATE bot_shares SET allow_embed = ? WHERE bot_id = ?", boolInt(*allowEmbed), botID); err != nil {
				return err
			}
			out = SetShareOutcome{Changed: true, AllowEmbed: *allowEmbed}
			return nil
		}
		out = SetShareOutcome{AllowEmbed: oldAllow != 0}
		return nil
	})
	return out, err
}

func EnableShare(ctx context.Context, s *db.CoreStore, botID string) (*string, error) {
	out, err := SetShareEnabled(ctx, s, botID, nil)
	return out.Token, err
}

func RotateShare(ctx context.Context, s *db.CoreStore, botID string) (*string, error) {
	token, err := NewToken()
	if err != nil {
		return nil, err
	}
	var done int64
	err = s.Write(ctx, func(q db.CoreConn) error {
		n, err := execRows(ctx, q, `UPDATE bot_shares SET token_hash = ?, token_hint = ?, token = ?, rotated_at = ? WHERE bot_id = ? AND EXISTS (
           SELECT 1 FROM shared_bots r `+sharedBotLive+` WHERE r.bot_id = bot_shares.bot_id
         )`, TokenHash(token), tokenHint(token), token, db.Now(), botID)
		done = n
		return err
	})
	if err != nil || done != 1 {
		return nil, err
	}
	return &token, nil
}

func DisableShare(ctx context.Context, s *db.CoreStore, botID string) (bool, error) {
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		v, err := execRows(ctx, q, "DELETE FROM bot_shares WHERE bot_id = ?", botID)
		n = v
		return err
	})
	return n > 0, err
}

func ResolveShare(ctx context.Context, s *db.CoreStore, token string) (*string, error) {
	if !TokenShapeOK(token) {
		return nil, nil
	}
	want := TokenHash(token)
	var botID, have string
	var out *string
	err := s.Read(func(q db.CoreConn) error {
		ok, err := queryOne(ctx, q, `SELECT s.bot_id, s.token_hash FROM bot_shares s
           JOIN shared_bots r ON r.bot_id = s.bot_id
           JOIN bots b ON b.id = s.bot_id AND b.deleted_at IS NULL
           JOIN projects p ON p.id = b.project_id AND p.deleted_at IS NULL
          WHERE s.token_hash = ?`, []any{want}, &botID, &have)
		if err != nil || !ok {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(have), []byte(want)) == 1 {
			out = &botID
		}
		return nil
	})
	return out, err
}

func TouchShare(ctx context.Context, s *db.CoreStore, botID string) {
	_ = s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, "UPDATE bot_shares SET last_used_at = ? WHERE bot_id = ? AND (last_used_at IS NULL OR last_used_at < ?)", db.Now(), botID, db.IsoIn(-60))
		return err
	})
}

func RevokeBot(ctx context.Context, s *db.CoreStore, botID string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, "DELETE FROM bot_shares WHERE bot_id = ?", botID)
		return err
	})
}

func ProjectShareIDs(ctx context.Context, s *db.CoreStore, projectID string) ([]string, error) {
	var out []string
	err := s.Read(func(q db.CoreConn) error {
		return queryEach(ctx, q, "SELECT s.bot_id FROM bot_shares s JOIN bots b ON b.id = s.bot_id WHERE b.project_id = ?", []any{projectID}, func(r *sql.Rows) error {
			var id string
			if err := r.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
			return nil
		})
	})
	return out, err
}

func RevokeProject(ctx context.Context, s *db.CoreStore, projectID string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, "DELETE FROM bot_shares WHERE bot_id IN (SELECT id FROM bots WHERE project_id = ?)", projectID)
		return err
	})
}
