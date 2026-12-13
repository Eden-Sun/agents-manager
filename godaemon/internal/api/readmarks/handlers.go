package readmarks

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type markIn struct {
	_         struct{} `serde:"MarkIn"`
	At        *string  `json:"at"`
	MessageID *string  `json:"message_id"`
}

func validMessageID(id string) bool {
	return len(id) <= 64 && strings.IndexFunc(id, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_:.", c))
	}) < 0
}

func bad(message string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": message}}
}

func markAt(raw, messageAt *string, now string) (string, *apierr.Error) {
	var requested, bound string
	var ok bool
	if raw != nil && strings.TrimSpace(*raw) != "" {
		if _, ok = rstime.ParseRFC3339(*raw); ok {
			requested, ok = normalizeAt(*raw, now)
		}
		if !ok {
			return "", bad("at must be an RFC 3339 timestamp")
		}
	}
	if messageAt != nil {
		if bound, ok = normalizeAt(*messageAt, now); !ok {
			return "", apierr.Upstream(errors.New("message has an invalid created_at"))
		}
	}
	switch {
	case requested != "" && bound != "" && requested != bound:
		return "", bad("at must match the message identified by message_id")
	case bound != "":
		return bound, nil
	case requested != "":
		return requested, nil
	}
	return now, nil
}

func mark(ctx context.Context, d deps.Deps, rw *sql.DB, botID string, in markIn) (out map[string]any, advanced bool, e *apierr.Error) {
	var found int
	err := d.DB.QueryRowContext(ctx, "SELECT 1 FROM bots WHERE id = ?", botID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "what": "bot"}}
	}
	if err != nil {
		return nil, false, apierr.Upstream(err)
	}
	messageID := ""
	if in.MessageID != nil {
		messageID = *in.MessageID
	}
	if !validMessageID(messageID) {
		return nil, false, bad("message_id must be a message id (at most 64 characters of A-Z a-z 0-9 - _ : .)")
	}
	var messageAt *string
	if messageID != "" {
		var created string
		err := d.DB.QueryRowContext(ctx, `SELECT m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id
		  WHERE c.bot_id = ? AND m.id = ?`, botID, messageID).Scan(db.StrictDests(&created)...)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, bad("message_id must identify a message in this bot's conversation")
		}
		if err != nil {
			return nil, false, apierr.Upstream(err)
		}
		messageAt = &created
	}
	at, e := markAt(in.At, messageAt, db.Now())
	if e != nil {
		return nil, false, e
	}
	var m Mark
	if err := db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		var err error
		m, advanced, err = markInTx(ctx, tx, botID, at, messageID)
		return err
	}); err != nil {
		return nil, false, apierr.FromWrite(err)
	}
	unread, err := unreadFor(context.WithoutCancel(ctx), d.DB, botID)
	if err != nil {
		return nil, false, apierr.Upstream(err)
	}
	return map[string]any{"bot_id": botID, "read_mark": m, "unread": unread}, advanced, nil
}

func serve(w http.ResponseWriter, r *http.Request) {
	d := *deps.Current()
	if !deps.CanEmit() {
		deps.Proxy(w, r)
		return
	}
	var in markIn
	if !axumbody.Path(w, r, "id") || !axumbody.ReadOptional(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	rw, err := db.SharedRW(d.DataDir)
	if err != nil {
		slog.Warn("readmarks 寫入池開不起來，轉給 Rust", "error", err)
		deps.Proxy(w, r)
		return
	}
	out, advanced, e := mark(r.Context(), d, rw, id, in)
	if e != nil {
		e.Write(w)
		return
	}
	deps.EmitAfterCommit("bot_read_seen", map[string]any{"bot_id": id})()
	if advanced {
		deps.EmitAfterCommit("bot_read", out)()
	}
	apierr.JSON(w, http.StatusOK, out)
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/read", "readmarks", deps.UserAndProxiedBot, http.HandlerFunc(serve))
}
