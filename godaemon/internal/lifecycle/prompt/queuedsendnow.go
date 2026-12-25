package prompt

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/panetext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	queuedSendNowNote = "改成現在插入：這一則不再排隊，改用插隊送出，送出的是下面那一則。"
	queuedUserTurnSQL = "SELECT t.status, t.queue_class, t.awaits_idle, t.awaits_start, t.conversation_id, t.created_at, m.content, m.attachments_json, m.reply_quote_json, m.relay_from\n" +
		"           FROM turns t JOIN messages m ON m.turn_id = t.id AND m.role = 'user' WHERE t.id = ? ORDER BY m.created_at, m.rowid LIMIT 1"
	admittedSendSQL = "SELECT (SELECT COUNT(*) FROM turns WHERE conversation_id = ? AND client_request_id = ?) + (SELECT COUNT(*) FROM codex_steers WHERE bot_id = ? AND client_request_id = ?)"
	turnNotQueued   = "turn_not_queued"
	sendNowFailed   = "send_now_failed"
)

type queuedUserTurn struct {
	id, conv, text string
	queuedAt       string
	attachments    []string
	reply          *string
}

func (o *Orchestrator) SendQueuedTurnNow(ctx context.Context, turn, expectRun string) (ports.PromptOut, error) {
	var found *db.Turn
	var owner string
	if err := o.d.Store.Read(func(q db.CoreConn) (err error) {
		found, owner, err = db.TurnWithOwner(ctx, q, turn)
		return err
	}); err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if found == nil {
		return ports.PromptOut{}, lcNotFound("turn")
	}
	bot, err := readBot(ctx, o.d.Store, owner)
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return ports.PromptOut{}, lcNotFound("bot")
	}
	if kinds.IsAPI(bot.Kind) {
		return ports.PromptOut{}, notQueuedUserTurn(turn, found.Status)
	}
	guard, err := o.d.Locks.LockBot(ctx, ports.BotID(owner))
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	defer guard.Unlock()
	detached, cancel, err := detachAfterLock(ctx)
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	defer cancel()
	return o.sendQueuedTurnNowLocked(detached, guard, *bot, turn, expectRun)
}

func notQueuedUserTurn(turn, status string) *ports.LcError {
	return lcConflict(turnNotQueued, map[string]any{"turn_id": turn, "status": status})
}

func (o *Orchestrator) queuedUserTurn(ctx context.Context, turn string) (*queuedUserTurn, error) {
	var status, class, conv, queuedAt, content string
	var awaitsIdle, awaitsStart int64
	var encoded, reply, from sql.NullString
	err := o.d.Store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, queuedUserTurnSQL, []any{turn}, &status, &class, &awaitsIdle, &awaitsStart, &conv, &queuedAt, &content, &encoded, &reply, &from)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notQueuedUserTurn(turn, "")
	}
	if err != nil {
		return nil, lcUp(err)
	}
	if status != "queued" || class != string(ports.QueueClassUser) || awaitsIdle != 1 || awaitsStart != 0 || from.Valid {
		return nil, notQueuedUserTurn(turn, status)
	}
	out := &queuedUserTurn{id: turn, conv: conv, text: content, queuedAt: queuedAt, attachments: []string{}}
	if reply.Valid {
		out.reply = &reply.String
	}
	if encoded.Valid {
		var items []struct {
			ID string `json:"id"`
		}
		if err := serdejson.Unmarshal([]byte(encoded.String), &items); err != nil {
			return nil, lcUp(err)
		}
		for _, a := range items {
			out.attachments = append(out.attachments, a.ID)
		}
	}
	return out, nil
}

func (o *Orchestrator) sendQueuedTurnNowLocked(ctx context.Context, guard ports.BotLockGuard, bot db.Bot, turn, expectRun string) (ports.PromptOut, error) {
	if o.onPhone(bot.ID) {
		return ports.PromptOut{}, phoneRefusal()
	}
	queued, err := o.queuedUserTurn(ctx, turn)
	if err != nil {
		return ports.PromptOut{}, err
	}
	run, err := readActiveRun(ctx, o.d.Store, bot.ID)
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if run == nil || run.State != "running" || run.ID != expectRun {
		body := map[string]any{"turn_id": turn, "expected_run_id": expectRun}
		if run != nil {
			body["run_id"] = run.ID
		}
		return ports.PromptOut{}, lcConflict("superseded_run", body)
	}
	inFlight, err := readInFlight(ctx, o.d.Store, run.ID)
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if inFlight != nil {
		_, refused, err := o.sendNowGate(ctx, bot, *run, inFlight)
		if err != nil {
			return ports.PromptOut{}, err
		}
		if refused != queue.Allowed {
			return ports.PromptOut{}, lcConflict("send_now_refused", map[string]any{"turn_id": turn, "send_now_refused": refused.Code(), "send_now_message": refused.Message()})
		}
	}
	var revoked *queue.Revoked
	if err := o.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
		revoked, err = queue.RevokeQueuedTurnTx(ctx, q, turn, queuedSendNowNote)
		return err
	}); err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if revoked == nil {
		return ports.PromptOut{}, notQueuedUserTurn(turn, "")
	}
	o.d.Prompts.PublishPromptMessage(ctx, bot.ID, revoked.Message.ID)
	if err := o.d.Prompts.d.Turns.TurnChanged(ctx, ports.TurnID(turn)); err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	relay := TrustedRelay(nil)
	relay.ReplyJSON = queued.reply
	crid := db.NewULID()
	out, sendErr := o.innerLocked(ctx, guard, PromptRequest{BotID: bot.ID, Text: queued.text, ClientRequestID: crid, AttachmentIDs: queued.attachments, Relay: relay, SendNow: true}, nil)
	if sendErr == nil {
		return out, nil
	}
	var admitted int64
	if err := o.d.Store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, admittedSendSQL, []any{queued.conv, crid, bot.ID, crid}, &admitted)
	}); err != nil || admitted > 0 {
		return ports.PromptOut{}, sendErr
	}
	return ports.PromptOut{}, o.requeueAfterSendNow(ctx, bot, *queued, crid, relay, sendErr)
}

func (o *Orchestrator) requeueAfterSendNow(ctx context.Context, bot db.Bot, queued queuedUserTurn, crid string, relay RelaySrc, cause error) error {
	body := map[string]any{"turn_id": queued.id, "detail": sendNowCause(cause)}
	files, err := o.d.Attach.Resolve(ctx, ports.BotID(bot.ID), queued.attachments)
	var out ports.PromptOut
	if err == nil {
		deliver := panetext.ForPane(bot.Kind, o.d.Reply.Compose(o.d.Attach.DeliverText(queued.text, files), queued.reply))
		req := PromptRequest{BotID: bot.ID, Text: queued.text, ClientRequestID: crid, AttachmentIDs: queued.attachments, Relay: relay}
		out, err = o.queueAwaiting(ctx, req, preGate{bot: bot, conv: queued.conv, files: files, deliver: deliver, putBackAt: queued.queuedAt})
	}
	if err != nil {
		body["requeued"] = false
		body["text"] = queued.text
		body["attachments"] = queued.attachments
		return lcConflict(sendNowFailed, body)
	}
	o.d.Flush.ScheduleFlushQueued(ports.BotID(bot.ID))
	body["requeued"] = true
	body["requeued_turn_id"] = out.TurnID
	return lcConflict(sendNowFailed, body)
}

func sendNowCause(err error) string {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		if reason, ok := lc.Body["reason"].(string); ok && reason != "" {
			return reason
		}
		if lc.Message != "" {
			return lc.Message
		}
	}
	return err.Error()
}
