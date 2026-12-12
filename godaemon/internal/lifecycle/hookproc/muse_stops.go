package hookproc

import (
	"context"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func (p *Processor) completionUserTexts(ctx context.Context, c completion) ([]string, error) {
	e := c.e
	path := c.path
	if e.provider == "muse" {
		path = nil
	}
	if text := p.hookUserText(ctx, c.user, e.body.Payload, path); text != nil {
		return []string{*text}, nil
	}
	if e.provider != "muse" || deref(e.kind.SessionID) == "" || deref(e.kind.TurnID) == "" {
		return nil, nil
	}
	var texts []string
	err := p.read(func(q db.CoreConn) error {
		var err error
		texts, err = column(ctx, q, `SELECT json_extract(body_json, '$.payload.prompt') FROM hook_events
          WHERE bot_id=? AND provider='muse'
            AND json_extract(body_json, '$.payload.hook_event_name')='UserPromptSubmit'
            AND json_extract(body_json, '$.payload.session_id')=?
            AND COALESCE(json_extract(body_json, '$.payload.prompt_id'), json_extract(body_json, '$.payload.turn_id'))=?
            AND json_type(body_json, '$.payload.prompt')='text'
            AND COALESCE(json_extract(body_json, '$.payload.agent_id'), '')=''
            AND COALESCE(json_extract(body_json, '$.payload.agent_type'), '')=''
          ORDER BY rowid`, e.bot.ID, e.kind.SessionID, e.kind.TurnID)
		return err
	})
	return slices.DeleteFunc(texts, func(text string) bool { return strings.TrimSpace(text) == "" }), err
}

func noneMatch(prompts, evidence []string) bool {
	return len(evidence) != 0 && !slices.ContainsFunc(evidence, func(seen string) bool {
		return !hookrecv.AnswersNoneOf(prompts, &seen)
	})
}

func (p *Processor) museStopPredatesDelivery(ctx context.Context, e *event, turn *db.Turn) (bool, error) {
	received, hasReceived := rstime.ParseRFC3339(deref(e.body.ReceivedAt))
	delivered, hasDelivered := rstime.ParseRFC3339(deref(turn.DeliveredAt))
	if !hasReceived || !hasDelivered || !received.Instant.Before(delivered.Instant) {
		return false, nil
	}
	host, err := p.botHost(ctx, e.bot.ID)
	return host == db.LocalHost, err
}

func (p *Processor) reviseMuseReply(ctx context.Context, bot ports.BotID, turn, text string, eventID *string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	var updated *db.Message
	resultTurn := turn
	err := p.write(ctx, func(q db.CoreConn) error {
		original, err := db.Fetch[db.Turn](ctx, q, turn)
		if err != nil || original == nil || original.Status != "completed" {
			return err
		}
		messageID, found, err := scalar[string](ctx, q, `SELECT id FROM messages
          WHERE turn_id=? AND role='assistant' AND source='hook' AND rewound_at IS NULL
          ORDER BY created_at DESC,rowid DESC LIMIT 1`, turn)
		if err != nil {
			return err
		}
		if found {
			message, err := db.Fetch[db.Message](ctx, q, messageID)
			if err != nil || message != nil && message.Content == text {
				return err
			}
		}
		noticed, _, err := scalar[bool](ctx, q, `SELECT EXISTS(SELECT 1 FROM relay_requests r WHERE r.to_turn_id=? AND
           (r.notified_at IS NOT NULL OR EXISTS(
             SELECT 1 FROM turns n JOIN conversations c ON c.id=n.conversation_id
              WHERE c.bot_id=r.from_bot_id AND n.client_request_id='relay-result:' || r.id || ':r' || r.attempts
                AND n.delivery<>'failed'
           )))`, turn)
		if err != nil {
			return err
		}
		now := db.Now()
		if noticed {
			resultTurn = db.NewULID()
			link := muse.StopFollowupPrefix + turn + ":" + resultTurn
			if _, err := q.ExecContext(ctx, `INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,completed_at,source_event_id)
               VALUES (?,?,?,'external','completed','ok',?,?,?,?)`, resultTurn, original.ConversationID, original.RunID, link, now, now, eventID); err != nil {
				return err
			}
			messageID = ""
		} else if _, err := q.ExecContext(ctx, "UPDATE turns SET source_event_id=COALESCE(?,source_event_id) WHERE id=?", eventID, turn); err != nil {
			return err
		}
		if messageID != "" {
			if _, err := q.ExecContext(ctx, "UPDATE messages SET content=?,updated_at=? WHERE id=?", text, now, messageID); err != nil {
				return err
			}
			updated, err = db.Fetch[db.Message](ctx, q, messageID)
			return err
		}
		msg, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: original.ConversationID, TurnID: &resultTurn, Role: "assistant", Content: text, Source: "hook"})
		updated = &msg
		return err
	})
	if err != nil || updated == nil {
		return "", err
	}
	p.Host.EmitMessageAdded(ctx, bot, *updated)
	p.Host.EmitTurn(ctx, ports.TurnID(resultTurn))
	return resultTurn, nil
}
