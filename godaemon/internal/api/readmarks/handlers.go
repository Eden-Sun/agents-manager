package readmarks

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type markIn struct {
	at, messageID *string
}

func decode(r *http.Request) (in markIn, ok bool) {
	if len(r.Header.Values("Content-Type")) == 0 {
		return in, true
	}
	ok = axumjson.Decode(r, map[string]axumjson.Field{"at": {Dst: &in.at}, "message_id": {Dst: &in.messageID}})
	return in, ok
}

func validMessageID(id string) bool {
	return len(id) <= 64 && strings.IndexFunc(id, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_:.", c))
	}) < 0
}

func bad(message string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": message}}
}

func markAt(raw, messageAt *string, now string) (at string, e *apierr.Error, unsure bool) {
	var requested, bound string
	var ok bool
	if raw != nil && strings.TrimSpace(*raw) != "" {
		if requested, ok = normalizeAt(*raw, now); !ok {
			return "", nil, true
		}
	}
	if messageAt != nil {
		if bound, ok = normalizeAt(strings.TrimSpace(*messageAt), now); !ok {
			return "", nil, true
		}
	}
	switch {
	case requested != "" && bound != "" && requested != bound:
		return "", bad("at must match the message identified by message_id"), false
	case bound != "":
		return bound, nil, false
	case requested != "":
		return requested, nil, false
	}
	return now, nil, false
}

func mark(ctx context.Context, d deps.Deps, rw *sql.DB, botID string, in markIn) (out map[string]any, advanced bool, e *apierr.Error, forward bool) {
	var found int
	err := d.DB.QueryRowContext(ctx, "SELECT 1 FROM bots WHERE id = ?", botID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "what": "bot"}}, false
	}
	if err != nil {
		return nil, false, apierr.Upstream(err), false
	}
	messageID := ""
	if in.messageID != nil {
		messageID = *in.messageID
	}
	if !validMessageID(messageID) {
		return nil, false, bad("message_id must be a message id (at most 64 characters of A-Z a-z 0-9 - _ : .)"), false
	}
	var messageAt *string
	if messageID != "" {
		var created string
		err := d.DB.QueryRowContext(ctx, `SELECT m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id
		  WHERE c.bot_id = ? AND m.id = ?`, botID, messageID).Scan(&created)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, bad("message_id must identify a message in this bot's conversation"), false
		}
		if err != nil {
			return nil, false, apierr.Upstream(err), false
		}
		messageAt = &created
	}
	at, e, unsure := markAt(in.at, messageAt, db.Now())
	if e != nil || unsure {
		return nil, false, e, unsure
	}
	var m Mark
	if err := db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		var err error
		m, advanced, err = markInTx(ctx, tx, botID, at, messageID)
		return err
	}); err != nil {
		return nil, false, apierr.FromWrite(err), false
	}
	unread, err := unreadFor(context.WithoutCancel(ctx), d.DB, botID)
	if err != nil {
		return nil, false, apierr.Upstream(err), false
	}
	return map[string]any{"bot_id": botID, "read_mark": m, "unread": unread}, advanced, nil, false
}

func serve(w http.ResponseWriter, r *http.Request) {
	d := *deps.Current()
	id := r.PathValue("id")
	if !deps.CanEmit() || !utf8.ValidString(id) {
		deps.Proxy(w, r)
		return
	}
	in, ok := decode(r)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	rw, err := db.SharedRW(d.DataDir)
	if err != nil {
		slog.Warn("readmarks 寫入池開不起來，轉給 Rust", "error", err)
		deps.Proxy(w, r)
		return
	}
	out, advanced, e, forward := mark(r.Context(), d, rw, id, in)
	switch {
	case forward:
		deps.Proxy(w, r)
	case e != nil:
		e.Write(w)
	default:
		deps.EmitAfterCommit("bot_read_seen", map[string]any{"bot_id": id})()
		if advanced {
			deps.EmitAfterCommit("bot_read", out)()
		}
		apierr.JSON(w, http.StatusOK, out)
	}
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/read", "readmarks", deps.UserAndProxiedBot, http.HandlerFunc(serve))
}
