package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

func init() {
	deps.RouteGroup("/api/relay-requests/{id}/reply", Group, deps.UserAndBot, ready(relayReply))
}

type replyRefusal string

func (e replyRefusal) Error() string { return string(e) }

func oneRow(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	return rows.Close()
}

func relayReply(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var turn *string
	if !decodeQuery(w, r, axumjson.Option("turn", &turn)) {
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	var from, to, state string
	var toTurn sql.NullString
	err := rt.Store.Read(func(q db.CoreConn) error {
		return oneRow(ctx, q, "SELECT from_bot_id,to_bot_id,to_turn_id,state FROM relay_requests WHERE id=?", []any{id}, &from, &to, &toTurn, &state)
	})
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeErr(w, upstreamErr(err))
		return
	}
	p := principal(r)
	if caller, isBot := p.CallerBot(); isBot && !(found && caller == from) {
		allowed := false
		if found {
			if allowed, err = deps.PrincipalMayGet(ctx, p, "/api/bots/"+url.PathEscape(to)+"/messages"); err != nil {
				writeErr(w, upstreamErr(err))
				return
			}
		}
		if !allowed {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "bot_resource_scope", "bot_id": caller})
			return
		}
	}
	if !found {
		writeErr(w, notFound("relay request"))
		return
	}
	turnID, reply := "", ""
	switch {
	case turn != nil && (!toTurn.Valid || *turn != toTurn.String):
		turnID = *turn
		reply, err = followupReply(ctx, rt, id, from, to, toTurn.String, turnID)
	case !toTurn.Valid && state == "failed":
		err = replyRefusal("request_failed")
	case !toTurn.Valid && state == "answered":
		err = replyRefusal("reply_unavailable")
	case !toTurn.Valid:
		err = replyRefusal("not_answered")
	default:
		turnID = toTurn.String
		reply, err = turnReply(ctx, rt, turnID)
	}
	var refusal replyRefusal
	switch {
	case errors.As(err, &refusal):
		writeErr(w, conflict(string(refusal), nil))
	case err != nil:
		writeErr(w, upstreamErr(err))
	default:
		apierr.JSON(w, http.StatusOK, map[string]any{"request_id": id, "turn_id": turnID, "chars": utf8.RuneCountInString(reply), "reply": reply})
	}
}

func turnReply(ctx context.Context, rt *Runtime, turnID string) (string, error) {
	var status string
	var reply sql.NullString
	var mixed bool
	err := rt.Store.Read(func(q db.CoreConn) error {
		if err := oneRow(ctx, q, "SELECT t.status,"+db.TurnReplyContentSQL("t.id")+" FROM turns t WHERE t.id=?", []any{turnID}, &status, &reply); err != nil {
			return err
		}
		return oneRow(ctx, q, db.MixedTurnInputSQL, []any{turnID}, &mixed)
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", replyRefusal("reply_unavailable")
	case err != nil:
		return "", err
	case status == "queued" || status == "in_flight":
		return "", replyRefusal("not_answered")
	case status == "failed":
		return "", replyRefusal("turn_failed")
	case mixed:
		return "", replyRefusal("mixed_input")
	}
	parts, supplemented, err := lcaux.SupplementedReplies(ctx, rt.Store, turnID)
	if err != nil {
		return "", err
	}
	out := reply.String
	if supplemented && len(parts) > 0 {
		out = lcaux.FullReplies(parts)
	}
	if strings.TrimSpace(out) == "" {
		return "", replyRefusal("no_reply")
	}
	return out, nil
}

func followupReply(ctx context.Context, rt *Runtime, id, from, to, origin, turnID string) (string, error) {
	var kind string
	var notices []string
	var later bool
	err := rt.Store.Read(func(q db.CoreConn) error {
		if err := oneRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id JOIN turns o ON o.id=?
			WHERE t.id=? AND c.bot_id=? AND t.rowid>o.rowid)`, []any{origin, turnID, to}, &later); err != nil || !later {
			return err
		}
		if err := oneRow(ctx, q, "SELECT kind FROM bots WHERE id=?", []any{from}, &kind); err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, `SELECT m.content FROM turns t JOIN conversations c ON c.id=t.conversation_id JOIN messages m ON m.turn_id=t.id AND m.role='user'
			WHERE c.bot_id=? AND substr(t.client_request_id,1,length(?))=?`, from, "relay-result:"+id+":f:", "relay-result:"+id+":f:")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var content string
			if err := rows.Scan(&content); err != nil {
				return err
			}
			notices = append(notices, content)
		}
		return rows.Err()
	})
	if err != nil {
		return "", err
	}
	if !later {
		return "", replyRefusal("turn_not_notified")
	}
	reply, err := turnReply(ctx, rt, turnID)
	for _, n := range notices {
		if err == nil && relay.NoticeIncludesReply(n, id, reply, kind) {
			return reply, nil
		}
	}
	return "", replyRefusal("turn_not_notified")
}
