package prompt

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	queuedSendNowNote = "改成現在插入：這一則不再排隊，改用插隊送出，送出的是下面那一則。"
	queuedUserTurnSQL = "SELECT t.status, t.queue_class, t.awaits_idle, t.awaits_start, m.content, m.attachments_json, m.reply_quote_json, m.relay_from\n" +
		"           FROM turns t JOIN messages m ON m.turn_id = t.id AND m.role = 'user' WHERE t.id = ? ORDER BY m.created_at, m.rowid LIMIT 1"
	replacedNoteSQL     = "SELECT id FROM messages WHERE turn_id=? AND role='system' AND content=?"
	dropReplacedNoteSQL = "DELETE FROM messages WHERE turn_id=? AND role='system' AND content=?"
	attachBackSQL       = "UPDATE attachments SET message_id=(SELECT id FROM messages WHERE turn_id=? AND role='user' ORDER BY created_at, rowid LIMIT 1) WHERE message_id=?"
	turnNotQueued       = "turn_not_queued"
	sendNowFailed       = "send_now_failed"
)

type queuedUserTurn struct {
	text        string
	attachments []string
	reply       *string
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
	var status, class, content string
	var awaitsIdle, awaitsStart int64
	var encoded, reply, from sql.NullString
	err := o.d.Store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, queuedUserTurnSQL, []any{turn}, &status, &class, &awaitsIdle, &awaitsStart, &content, &encoded, &reply, &from)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notQueuedUserTurn(turn, "")
	}
	if err != nil {
		return nil, lcUp(err)
	}
	if status != "queued" || class != string(ports.QueueClassUser) || (awaitsIdle != 1 && awaitsStart != 1) || from.Valid {
		return nil, notQueuedUserTurn(turn, status)
	}
	out := &queuedUserTurn{text: content, attachments: []string{}}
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
	relay := TrustedRelay(nil)
	relay.ReplyJSON = queued.reply
	out, sendErr := o.innerLocked(ctx, guard, PromptRequest{BotID: bot.ID, Text: queued.text, ClientRequestID: turnctl.SendNowRequestID(turn),
		AttachmentIDs: queued.attachments, Relay: relay, SendNow: true, Replaces: turn}, nil)
	held, status, err := o.replacedState(ctx, turn)
	switch {
	case err != nil:
		slog.Warn("could not read whether a send-now took its queued message; treating it as taken", "turn", turn, "error", err)
		o.closeReplaced(ctx, bot.ID, turn)
	case held:
		o.closeReplaced(ctx, bot.ID, turn)
	case sendErr != nil && status != "queued":
		return ports.PromptOut{}, lcConflict("superseded_run", map[string]any{"turn_id": turn, "expected_run_id": expectRun, "status": status, "detail": sendNowCause(sendErr)})
	case sendErr != nil:
		o.d.Flush.ScheduleFlushQueued(ports.BotID(bot.ID))
		return ports.PromptOut{}, lcConflict(sendNowFailed, map[string]any{"turn_id": turn, "detail": sendNowCause(sendErr), "requeued": true, "requeued_turn_id": turn})
	}
	return out, sendErr
}

func (o *Orchestrator) replacedState(ctx context.Context, turn string) (held bool, status string, err error) {
	err = o.d.Store.Read(func(q db.CoreConn) error {
		if held, err = turnctl.HeldForSendNow(ctx, q, turn); err != nil {
			return err
		}
		return queryRow(ctx, q, "SELECT status FROM turns WHERE id=?", []any{turn}, &status)
	})
	return held, status, err
}

func holdReplaced(ctx context.Context, q db.CoreConn, turn string) error {
	held, err := turnctl.HoldForSendNow(ctx, q, turn)
	if err != nil {
		return lcUp(err)
	}
	if !held {
		return notQueuedUserTurn(turn, "")
	}
	var conv string
	if err := queryRow(ctx, q, "SELECT conversation_id FROM turns WHERE id=?", []any{turn}, &conv); err != nil {
		return lcUp(err)
	}
	if _, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, TurnID: &turn, Role: "system", Content: queuedSendNowNote, Source: "system"}); err != nil {
		return lcUp(err)
	}
	return nil
}

func (o *Orchestrator) closeReplaced(ctx context.Context, bot, turn string) {
	recorded, noteID := true, ""
	if err := o.d.Store.Read(func(q db.CoreConn) (err error) {
		if recorded, err = turnctl.SendNowReplacementRecorded(ctx, q, turn); err != nil {
			return err
		}
		ids, err := messageIDs(ctx, q, replacedNoteSQL, turn, queuedSendNowNote)
		if len(ids) > 0 {
			noteID = ids[0]
		}
		return err
	}); err != nil {
		slog.Warn("could not read what a send-now left behind", "turn", turn, "error", err)
	}
	if noteID != "" {
		o.d.Prompts.PublishPromptMessage(ctx, bot, noteID)
	}
	delivery, note := "failed", ""
	if !recorded {
		delivery, note = "unknown", stop.ReplacedUnknownNote
	}
	if _, err := o.d.Owed.Closed(ctx, ports.BotID(bot), ports.TurnID(turn), delivery, note); err != nil {
		slog.Warn("a queued message was sent now but its own row could not be closed yet", "turn", turn, "error", err)
	}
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
