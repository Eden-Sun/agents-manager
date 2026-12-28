package hookproc

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const submitLeadsTurn = 10 * time.Second

func (p *Processor) ignored(ctx context.Context, e *event, eventID *string) error {
	switch {
	case (e.provider == "claude" || e.provider == "muse") && e.kind.Why == "UserPromptSubmit":
		return p.userPromptSubmit(ctx, e, eventID)
	case e.provider == "agy" && e.kind.Why == hookrecv.AgyNotIdleReason && e.run != nil:
		return p.agyNotIdle(ctx, e, eventID)
	}
	return nil
}

type terminalSubmit struct {
	turn    string
	message *db.Message
	created bool
}

func (p *Processor) userPromptSubmit(ctx context.Context, e *event, eventID *string) error {
	if e.run == nil {
		return nil
	}
	run, bot := *e.run, ports.BotID(e.bot.ID)
	if e.admitted != nil && e.fence != nil {
		var submitted *terminalSubmit
		if _, err := p.Host.RunIfCurrent(ctx, *e.fence, func(ctx context.Context) (err error) {
			submitted, err = p.openTerminalSubmit(ctx, run, e, eventID)
			return err
		}); err != nil {
			return err
		}
		if submitted != nil {
			if submitted.message != nil {
				p.Host.EmitMessageAdded(ctx, bot, *submitted.message)
			}
			if submitted.created {
				p.emitStatus(ctx, e.bot.ID)
				p.Host.EmitTurn(ctx, ports.TurnID(submitted.turn))
				p.Host.ArmProgress(ctx, ports.RunID(run.ID), bot, ports.TurnID(submitted.turn))
			}
		}
	}
	prompt := nonEmpty(e.body.Payload, "prompt_id")
	if prompt == nil {
		return nil
	}
	turn, err := p.inFlight(ctx, run.ID)
	if err != nil || turn == nil {
		return err
	}
	p.Interrupts.RememberPrompt(bot, ports.RunID(run.ID), ports.TurnID(turn.ID), *prompt)
	return nil
}

func (p *Processor) openTerminalSubmit(ctx context.Context, run db.Run, e *event, eventID *string) (out *terminalSubmit, err error) {
	raw, _ := str(e.body.Payload, "prompt")
	prompt := strings.TrimSpace(raw)
	if prompt == "" || strings.HasPrefix(prompt, "/") || strings.HasPrefix(prompt, "!") || transcriptread.IsCLIEcho(prompt) || turnclose.IsDaemonNotice(prompt) {
		return nil, nil
	}
	if run.State != "running" || run.AgentStatus != "working" && run.AgentStatus != "idle" ||
		e.body.Truncated || !blankOrAbsent(e.body.Payload, "agent_id") || !blankOrAbsent(e.body.Payload, "agent_type") {
		return nil, nil
	}
	if note, err := p.scheduledSubmitNote(ctx, e); err != nil {
		return nil, err
	} else if note != nil {
		return &terminalSubmit{message: note}, nil
	}
	err = p.write(ctx, func(q db.CoreConn) error {
		if eventID != nil {
			seen, _, err := scalar[bool](ctx, q, "SELECT EXISTS(SELECT 1 FROM turns WHERE claude_submit_event_id=?)", *eventID)
			if err != nil || seen {
				return err
			}
		}
		received := e.body.ReceivedAt
		if received != nil {
			late, err := submitIsLate(ctx, q, run, *received, nonEmpty(e.body.Payload, "prompt_id"))
			if err != nil || late {
				return err
			}
		}
		active, err := db.InFlightTurn(ctx, q, run.ID)
		if err != nil {
			return err
		}
		var turn string
		var created bool
		var rehomed *db.Message
		if active != nil {
			if active.Origin != "external" {
				return nil
			}
			predates, err := submitPredatesTurn(ctx, q, run, received, active.CreatedAt)
			if err != nil || predates {
				return err
			}
			if eventID != nil {
				if _, err := q.ExecContext(ctx, "UPDATE turns SET claude_submit_event_id=? WHERE id=? AND claude_submit_event_id IS NULL", *eventID, active.ID); err != nil {
					return err
				}
			}
			turn = active.ID
		} else {
			res, err := q.ExecContext(ctx, "UPDATE runs SET agent_status='working' WHERE id=? AND state='running' AND ended_at IS NULL\n"+
				"                 AND agent_status IN ('idle','working') AND native_session_id IS ?", run.ID, run.NativeSessionID)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				return err
			}
			turn, created = db.NewULID(), true
			if err := turnclose.InsertExternalTurn(ctx, q, turn, e.conv, run.ID, eventID); err != nil {
				return err
			}
			id, err := steeredSupplement(ctx, q, run, prompt, received)
			if err != nil {
				return err
			}
			if id != "" {
				if _, err := q.ExecContext(ctx, "UPDATE messages SET turn_id=? WHERE id=?", turn, id); err != nil {
					return err
				}
				if rehomed, err = db.Fetch[db.Message](ctx, q, id); err != nil {
					return err
				}
			}
		}
		hasPrompt, _, err := scalar[bool](ctx, q, "SELECT EXISTS(SELECT 1 FROM messages WHERE turn_id=? AND role='user')", turn)
		if err != nil {
			return err
		}
		message := rehomed
		if message == nil && !hasPrompt {
			echo, err := turnclose.InsertUserEcho(ctx, q, p.Relays, &run, e.conv, turn, prompt, "hook")
			if err != nil {
				return err
			}
			if echo.ID != "" {
				message = &echo
			}
		}
		out = &terminalSubmit{turn, message, created}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Processor) scheduledSubmitNote(ctx context.Context, e *event) (*db.Message, error) {
	promptID := nonEmpty(e.body.Payload, "prompt_id")
	path, _ := str(e.body.Payload, "transcript_path")
	if promptID == nil || path == "" || e.conv == "" {
		return nil, nil
	}
	tail, ok := transcriptread.ReadTail(ctx, p.Files, path, transcriptTail)
	if !ok {
		return nil, nil
	}
	taskID, text, at, scheduled := transcriptread.ScheduledByPromptID(tail, *promptID)
	if !scheduled {
		return nil, nil
	}
	content := transcriptread.ScheduledContent(strings.TrimSpace(text), taskID, at)
	var msg *db.Message
	err := p.write(ctx, func(q db.CoreConn) error {
		seen, _, err := scalar[bool](ctx, q, "SELECT EXISTS(SELECT 1 FROM messages WHERE conversation_id=? AND role='system' AND content=?)", e.conv, content)
		if err != nil || seen {
			return err
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: e.conv, Role: "system", Content: content, Source: "transcript"})
		if err != nil {
			return err
		}
		msg = &m
		return nil
	})
	return msg, err
}

func steeredSupplement(ctx context.Context, q db.CoreConn, run db.Run, prompt string, received *string) (id string, err error) {
	if received == nil {
		return "", nil
	}
	rows, err := q.QueryContext(ctx, "SELECT m.id, m.content FROM turns t\n"+
		"           JOIN messages m ON m.turn_id = t.id AND m.role = 'user' AND m.sent_via = 'supplement'\n"+
		"           JOIN codex_steers s ON s.message_id = m.id AND s.bot_id = ?\n"+
		"          WHERE t.id = (SELECT id FROM turns WHERE run_id = ? AND completed_at IS NOT NULL ORDER BY completed_at DESC LIMIT 1)\n"+
		"            AND ABS(julianday(?) - julianday(t.completed_at)) <= ?\n"+
		"          ORDER BY m.created_at DESC LIMIT 20", run.BotID, run.ID, *received, 10.0/86400.0)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var m, content string
		if err := rows.Scan(db.StrictDests(&m, &content)...); err != nil {
			return "", err
		}
		if id == "" && hookrecv.PromptTextsMatch(content, prompt) {
			id = m
		}
	}
	return id, rows.Err()
}

func submitPredatesTurn(ctx context.Context, q db.CoreConn, run db.Run, received *string, openedAt string) (bool, error) {
	if received == nil {
		return false, nil
	}
	fired, ok1 := rstime.ParseRFC3339(*received)
	opened, ok2 := rstime.ParseRFC3339(openedAt)
	if !ok1 || !ok2 || opened.Instant.Sub(fired.Instant) > submitLeadsTurn {
		return true, nil
	}
	later, _, err := scalar[bool](ctx, q, "SELECT EXISTS(SELECT 1 FROM hook_events e WHERE e.bot_id=? AND e.provider IN ('claude','muse')\n"+
		"            AND julianday(e.received_at)>julianday(?)\n"+
		"            AND json_extract(e.body_json,'$.run_id')=?\n"+
		"            AND json_extract(e.body_json,'$.payload.hook_event_name') IN ('UserPromptSubmit','Stop','StopFailure')\n"+
		"            AND COALESCE(json_extract(e.body_json,'$.payload.agent_id'),'')=''\n"+
		"            AND COALESCE(json_extract(e.body_json,'$.payload.agent_type'),'')='')", run.BotID, *received, run.ID)
	return later, err
}

func submitPromptID(ctx context.Context, q db.CoreConn, turn string) (string, error) {
	id, _, err := scalar[sql.NullString](ctx, q, "SELECT json_extract(e.body_json,'$.payload.prompt_id') FROM turns t JOIN hook_events e ON e.id=t.claude_submit_event_id WHERE t.id=?", turn)
	return strings.TrimSpace(id.String), err
}

func submitIsLate(ctx context.Context, q db.CoreConn, run db.Run, received string, prompt *string) (bool, error) {
	rows, err := q.QueryContext(ctx, "SELECT id, native_turn_id FROM turns WHERE run_id=? AND julianday(completed_at)>julianday(?)", run.ID, received)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	type finished struct {
		id     string
		native sql.NullString
	}
	var turns []finished
	for rows.Next() {
		var t finished
		if err := rows.Scan(db.StrictDests(&t.id, &t.native)...); err != nil {
			return false, err
		}
		turns = append(turns, t)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if prompt == nil {
		return len(turns) > 0, nil
	}
	for _, t := range turns {
		if t.native.Valid {
			if t.native.String == *prompt {
				return true, nil
			}
			continue
		}
		theirs, err := submitPromptID(ctx, q, t.id)
		if err != nil {
			return false, err
		}
		if theirs == "" || theirs == *prompt {
			return true, nil
		}
	}
	return false, nil
}

func alreadyLast(ctx context.Context, q db.CoreConn, turn, text string) (bool, error) {
	rows, err := q.QueryContext(ctx, "SELECT role, content FROM messages WHERE turn_id = ? AND role IN ('user','assistant') ORDER BY created_at DESC, rowid DESC LIMIT 1", turn)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	var role, content string
	if err := rows.Scan(db.StrictDests(&role, &content)...); err != nil {
		return false, err
	}
	return role == "assistant" && strings.TrimSpace(content) == strings.TrimSpace(text), rows.Err()
}

func appendReplyTx(ctx context.Context, q db.CoreConn, turn db.Turn, text string, eventID *string) (*db.Message, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	if same, err := alreadyLast(ctx, q, turn.ID, text); err != nil || same {
		return nil, err
	}
	id := db.NewULID()
	if eventID != nil {
		id = *eventID
	}
	res, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES (?,?,?,'assistant',?,'hook',0,?)",
		id, turn.ConversationID, turn.ID, text, db.Now())
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, err
	}
	return db.Fetch[db.Message](ctx, q, id)
}

func (p *Processor) appendReply(ctx context.Context, bot ports.BotID, turn db.Turn, text string, eventID *string) error {
	var added *db.Message
	if err := p.write(ctx, func(q db.CoreConn) (err error) {
		added, err = appendReplyTx(ctx, q, turn, text, eventID)
		return err
	}); err != nil {
		return err
	}
	if added != nil {
		p.Host.EmitMessageAdded(ctx, bot, *added)
		p.Host.EmitTurn(ctx, ports.TurnID(turn.ID))
	}
	return nil
}

func (p *Processor) agyNotIdle(ctx context.Context, e *event, eventID *string) error {
	run, bot := *e.run, ports.BotID(e.bot.ID)
	text, ok := str(e.body.Payload, "lastAssistantMessage")
	if !ok {
		text, _ = str(e.body.Payload, "last_assistant_message")
	}
	older, err := p.agyOlderOwner(ctx, e)
	if err != nil {
		return err
	}
	if older != nil {
		return p.appendReply(ctx, bot, *older, text, eventID)
	}
	turn, err := p.inFlight(ctx, run.ID)
	if err != nil || turn == nil {
		return err
	}
	if err := p.AgyBusy.RecordNotIdle(ctx, run, ports.TurnID(turn.ID), parseTime(e.body.ReceivedAt)); err != nil {
		return err
	}
	if turn.Delivery == "unknown" {
		sent, err := p.sentTexts(ctx, *turn)
		if err != nil {
			return err
		}
		if hookrecv.AnswersNoneOf(sent, agyInput(e.body.Payload)) {
			return nil
		}
	}
	if err := p.appendReply(ctx, bot, *turn, text, eventID); err != nil {
		return err
	}
	p.emitStatus(ctx, e.bot.ID)
	p.Host.ScheduleFlushQueued(bot)
	return nil
}
