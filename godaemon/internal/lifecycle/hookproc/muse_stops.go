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

func (p *Processor) completeRepeatedMuseStop(ctx context.Context, c completion, turn string) (string, error) {
	if strings.TrimSpace(c.text) == "" {
		return "", nil
	}
	e := c.e
	var original *db.Turn
	if err := p.read(func(q db.CoreConn) (err error) {
		original, err = db.Fetch[db.Turn](ctx, q, turn)
		return err
	}); err != nil || original == nil {
		return "", err
	}
	submitID, submitted, err := p.museSubmitAfterStop(ctx, c, *original)
	if err != nil {
		return "", err
	}
	user := p.hookUserText(ctx, c.user, e.body.Payload, nil)
	conflict := false
	if user != nil {
		prompts, err := p.sentTexts(ctx, *original)
		if err != nil {
			return "", err
		}
		conflict = !slices.ContainsFunc(prompts, func(prompt string) bool {
			return strings.TrimSpace(prompt) == strings.TrimSpace(*user)
		})
	}
	if !conflict && submitID == "" {
		return p.reviseMuseReply(ctx, ports.BotID(e.bot.ID), turn, c.text, c.eventID, e.body.ReceivedAt)
	}

	local := *e
	local.kind.TurnID = nil
	c.e = &local
	if user == nil {
		user = &submitted
	}
	c.user = user
	if submitID != "" && strings.TrimSpace(*user) == strings.TrimSpace(submitted) && e.admitted != nil && e.run != nil {
		active, err := p.inFlight(ctx, e.run.ID)
		if err != nil {
			return "", err
		}
		if active != nil && active.Origin == "external" && deref(active.ClaudeSubmitEventID) == submitID {
			return p.completeInFlight(ctx, c, *active)
		}
	}
	return p.insertCompletedExternal(ctx, c)
}

func (p *Processor) museSubmitAfterStop(ctx context.Context, c completion, original db.Turn) (id, prompt string, err error) {
	e := c.e
	err = p.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT s.id, json_extract(s.body_json,'$.payload.prompt')
			FROM hook_events s LEFT JOIN hook_events previous ON previous.id=?
			LEFT JOIN hook_events incoming ON incoming.id=?
			WHERE s.bot_id=? AND s.provider='muse'
			  AND json_extract(s.body_json,'$.payload.hook_event_name')='UserPromptSubmit'
			  AND json_extract(s.body_json,'$.payload.session_id')=?
			  AND COALESCE(json_extract(s.body_json,'$.payload.prompt_id'),json_extract(s.body_json,'$.payload.turn_id'))=?
			  AND COALESCE(json_extract(s.body_json,'$.payload.agent_id'),'')=''
			  AND COALESCE(json_extract(s.body_json,'$.payload.agent_type'),'')=''
			  AND json_type(s.body_json,'$.payload.prompt')='text'
			  AND TRIM(json_extract(s.body_json,'$.payload.prompt'))<>''
			  AND julianday(s.received_at)>julianday(COALESCE(previous.received_at,?))
			  AND julianday(s.received_at)<=julianday(COALESCE(incoming.received_at,?,?))
			ORDER BY julianday(s.received_at) DESC,s.rowid DESC LIMIT 1`,
			original.SourceEventID, c.eventID, e.bot.ID, e.kind.SessionID, e.kind.TurnID,
			original.CompletedAt, e.body.ReceivedAt, db.Now())
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(db.StrictDests(&id, &prompt)...)
	})
	return id, prompt, err
}

func (p *Processor) reviseMuseReply(ctx context.Context, bot ports.BotID, turn, text string, eventID, receivedAt *string) (string, error) {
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
		link := muse.StopFollowupPrefix + turn + ":"
		var latest, messageID, content, previousAt string
		rows, err := q.QueryContext(ctx, `SELECT t.id, COALESCE(m.id,''), COALESCE(m.content,''),
                 COALESCE(json_extract(e.body_json,'$.received_at'),json_extract(o.body_json,'$.received_at'),'')
            FROM turns t LEFT JOIN hook_events e ON e.id=t.source_event_id
            LEFT JOIN hook_events o ON o.id=?
            LEFT JOIN messages m ON m.id=(SELECT id FROM messages
              WHERE turn_id=t.id AND role='assistant' AND source='hook' AND rewound_at IS NULL
              ORDER BY created_at DESC,rowid DESC LIMIT 1)
            WHERE t.conversation_id=? AND (t.id=? OR (t.origin='external' AND t.client_request_id GLOB ?))
            ORDER BY t.rowid DESC LIMIT 1`, original.SourceEventID, original.ConversationID, turn, link+"*")
		if err != nil {
			return err
		}
		if !rows.Next() {
			err := rows.Err()
			rows.Close()
			return err
		}
		if err := rows.Scan(db.StrictDests(&latest, &messageID, &content, &previousAt)...); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		incoming, hasIncoming := rstime.ParseRFC3339(deref(receivedAt))
		previous, hasPrevious := rstime.ParseRFC3339(previousAt)
		if hasIncoming && hasPrevious && incoming.Instant.Before(previous.Instant) {
			return nil
		}
		if content == text {
			if eventID != nil && hasIncoming {
				_, err = q.ExecContext(ctx, "UPDATE turns SET source_event_id=? WHERE id=?", eventID, latest)
			}
			return err
		}
		noticed, _, err := scalar[bool](ctx, q, `SELECT EXISTS(SELECT 1 FROM relay_requests r WHERE r.to_turn_id=? AND
           (r.notified_at IS NOT NULL OR EXISTS(
             SELECT 1 FROM turns n JOIN conversations c ON c.id=n.conversation_id
              WHERE c.bot_id=r.from_bot_id AND n.client_request_id='relay-result:' || r.id || ':r' || r.attempts
                AND n.delivery<>'failed'
           ) OR EXISTS(
             SELECT 1 FROM turns n WHERE n.id=r.notice_turn_id
               AND n.status<>'queued' AND n.delivery<>'failed'
           )))`, turn)
		if err != nil {
			return err
		}
		createCorrection := noticed || latest != turn
		if createCorrection {
			mixed, _, err := scalar[bool](ctx, q, db.MixedTurnInputSQL, turn)
			if err != nil || mixed && latest != turn {
				return err
			}
			createCorrection = !mixed
		}
		now := db.Now()
		if createCorrection {
			resultTurn = db.NewULID()
			if _, err := q.ExecContext(ctx, `INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,completed_at,source_event_id)
               VALUES (?,?,?,'external','completed','ok',?,?,?,?)`, resultTurn, original.ConversationID, original.RunID, link+resultTurn, now, now, eventID); err != nil {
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
		if err != nil {
			return err
		}
		if resultTurn == turn {
			if _, err := q.ExecContext(ctx, "UPDATE messages SET updated_at=? WHERE id=?", now, msg.ID); err != nil {
				return err
			}
			msg.UpdatedAt = &now
		}
		updated = &msg
		return nil
	})
	if err != nil || updated == nil {
		return "", err
	}
	p.Host.EmitMessageAdded(ctx, bot, *updated)
	p.Host.EmitTurn(ctx, ports.TurnID(resultTurn))
	return resultTurn, nil
}
