package prompt

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	slotHolderSQL = "SELECT t.queue_class, t.awaits_idle, t.awaits_start,\n" +
		"                (SELECT m.relay_from FROM messages m WHERE m.turn_id = t.id AND m.role = 'user' ORDER BY m.created_at, m.rowid LIMIT 1),\n" +
		"                (SELECT m.relay_unverified FROM messages m WHERE m.turn_id = t.id AND m.role = 'user' ORDER BY m.created_at, m.rowid LIMIT 1)\n" +
		"           FROM turns t WHERE t.id = ?"
	awaitingSlotSQL = "SELECT id FROM turns WHERE conversation_id=? AND status='queued' AND awaits_idle=1 AND queue_class=? ORDER BY created_at, id LIMIT 1"
	occupantSQL     = "SELECT id FROM turns WHERE conversation_id=? AND status='queued' AND queue_class=? ORDER BY created_at, id LIMIT 1"
	awaitingTurnSQL = "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, queue_class, created_at, prompt_text, awaits_idle)\n         VALUES (?, ?, NULL, 'web', 'queued', 'pending', ?, ?, ?, ?, 1)"
	awaitingMsgSQL  = "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, relay_unverified, relay_auth, reply_quote_json, created_at)\n         VALUES (?, ?, ?, 'user', ?, 'web', ?, ?, ?, ?, ?)"
	queueSlotTaken  = "queue_slot_taken"
)

type AttachTx interface {
	BindTx(ctx context.Context, q db.CoreConn, msgID string, files []Attachment) error
}

type AgmOwnership interface {
	OwnsBot(ctx context.Context, bot db.Bot) (bool, error)
}

type BusySendDeps struct {
	Store   *db.CoreStore
	Prompts *Prompts
	Ledger  Ledger
	Attach  AttachTx
	Owned   AgmOwnership
}

type BusySender struct {
	d BusySendDeps

	afterSlotRead func(conv string)
}

func NewBusySender(d BusySendDeps) (*BusySender, error) {
	if d.Store == nil || d.Prompts == nil || d.Ledger == nil || d.Attach == nil || d.Owned == nil {
		return nil, ErrMissingDeps
	}
	return &BusySender{d: d}, nil
}

func (b *BusySender) slotTaken(ctx context.Context, turnID string) *ports.LcError {
	return lcConflict(queueSlotTaken, map[string]any{"turn_id": turnID, "holder": b.slotHolder(ctx, turnID)})
}

func (b *BusySender) slotHolder(ctx context.Context, turnID string) map[string]any {
	unknown := map[string]any{"kind": "unknown"}
	var class string
	var awaitsIdle, awaitsStart int64
	var from sql.NullString
	var unverified sql.NullInt64
	if err := b.d.Store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, slotHolderSQL, []any{turnID}, &class, &awaitsIdle, &awaitsStart, &from, &unverified)
	}); err != nil {
		return unknown
	}
	switch {
	case awaitsStart == 1:
		return map[string]any{"kind": "start"}
	case class == string(ports.QueueClassUser) && awaitsIdle == 1:
		return map[string]any{"kind": "user"}
	case class == string(ports.QueueClassDaemonNotice):
		return map[string]any{"kind": "daemon"}
	case !from.Valid:
		return unknown
	case !unverified.Valid || unverified.Int64 != 0:
		return map[string]any{"kind": "bot"}
	}
	bot, err := readBot(ctx, b.d.Store, from.String)
	if err != nil || bot == nil {
		return map[string]any{"kind": "bot", "bot_id": from.String}
	}
	kind := "bot"
	if owns, err := b.d.Owned.OwnsBot(ctx, *bot); err == nil && owns {
		kind = "agm"
	}
	return map[string]any{"kind": kind, "bot_id": bot.ID, "bot_name": bot.Name}
}

func firstID(ctx context.Context, q db.CoreConn, query string, args ...any) (string, error) {
	ids, err := messageIDs(ctx, q, query, args...)
	if err != nil || len(ids) == 0 {
		return "", err
	}
	return ids[0], nil
}

func (b *BusySender) RefuseIfSlotTaken(ctx context.Context, conv string, class ports.QueueClass) error {
	var existing string
	if err := b.d.Store.Read(func(q db.CoreConn) error {
		if class == ports.QueueClassUser {
			return turnctl.AdmitQueued(ctx, q, conv, class)
		}
		var err error
		existing, err = firstID(ctx, q, awaitingSlotSQL, conv, string(class))
		return err
	}); err != nil {
		if full := userQueueFull(err); full != nil {
			return full
		}
		return lcUp(err)
	}
	if existing != "" {
		return b.slotTaken(ctx, existing)
	}
	return nil
}

var errSlotTaken = errors.New("queue slot taken")

func userQueueFull(err error) *ports.LcError {
	var full *turnctl.UserQueueFull
	if !errors.As(err, &full) {
		return nil
	}
	return lcConflict(queueSlotTaken, full.Body())
}

func (b *BusySender) QueueAwaitingIdle(ctx context.Context, conv string, bot ports.BotID, text, deliver, crid string, relay RelaySrc, files []Attachment) (ports.PromptOut, error) {
	return b.queueAwaiting(ctx, conv, bot, text, deliver, crid, relay, files, "")
}

func (b *BusySender) RequeueInPlace(ctx context.Context, conv string, bot ports.BotID, text, deliver, crid string, relay RelaySrc, files []Attachment, queuedAt string) (ports.PromptOut, error) {
	return b.queueAwaiting(ctx, conv, bot, text, deliver, crid, relay, files, queuedAt)
}

func (b *BusySender) takeSlot(ctx context.Context, q db.CoreConn, conv string, class ports.QueueClass) (string, error) {
	if class == ports.QueueClassUser {
		return "", turnctl.AdmitQueued(ctx, q, conv, class)
	}
	return firstID(ctx, q, awaitingSlotSQL, conv, string(class))
}

func (b *BusySender) queueAwaiting(ctx context.Context, conv string, bot ports.BotID, text, deliver, crid string, relay RelaySrc, files []Attachment, putBackAt string) (ports.PromptOut, error) {
	turnID, msgID, now := db.NewULID(), db.NewULID(), db.Now()
	queuedAt := now
	if putBackAt != "" {
		queuedAt = putBackAt
	}
	var existing string
	var insertErr error
	err := b.d.Store.Write(ctx, func(q db.CoreConn) error {
		var err error
		if putBackAt == "" {
			if existing, err = b.takeSlot(ctx, q, conv, relay.QueueClass); err != nil {
				return err
			}
		}
		if b.afterSlotRead != nil {
			b.afterSlotRead(conv)
		}
		if existing != "" {
			return errSlotTaken
		}
		if _, err := q.ExecContext(ctx, awaitingTurnSQL, turnID, conv, crid, string(relay.QueueClass), queuedAt, deliver); err != nil {
			insertErr = err
			return err
		}
		if _, err := q.ExecContext(ctx, awaitingMsgSQL, msgID, conv, turnID, text, relay.From, relay.Unverified, relay.Auth, relay.ReplyJSON, now); err != nil {
			return err
		}
		return b.d.Attach.BindTx(ctx, q, msgID, files)
	})
	switch {
	case existing != "":
		return ports.PromptOut{}, b.slotTaken(ctx, existing)
	case insertErr != nil:
		if c := db.SQLiteExtendedCode(insertErr); relay.QueueClass != ports.QueueClassUser && (c == sqliteConstraintUnique || c == sqliteConstraintPrimaryKey) {
			var occupant string
			_ = b.d.Store.Read(func(q db.CoreConn) error {
				var err error
				occupant, err = firstID(ctx, q, occupantSQL, conv, string(relay.QueueClass))
				return err
			})
			if occupant != "" {
				return ports.PromptOut{}, b.slotTaken(ctx, occupant)
			}
		}
		return ports.PromptOut{}, QueueInsertError(string(bot), conv, insertErr)
	case err != nil:
		if full := userQueueFull(err); full != nil {
			return ports.PromptOut{}, full
		}
		return ports.PromptOut{}, lcUp(err)
	}
	b.d.Prompts.PublishPromptMessage(ctx, string(bot), msgID)
	b.d.Ledger.IngestUserPrompt(ctx, relay, bot, msgID, turnID, text)
	if err := b.d.Prompts.d.Turns.TurnChanged(ctx, ports.TurnID(turnID)); err != nil {
		slog.Warn("turn_changed after a busy admission failed", "turn", turnID, "error", err)
	}
	slog.Info("使用者 prompt 已持久排入忙碌 bot 的佇列", "bot", bot, "turn", turnID)
	return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: "queued"}, nil
}
