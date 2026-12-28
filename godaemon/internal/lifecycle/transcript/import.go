package transcript

import (
	"context"
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type Env struct {
	Store *db.CoreStore
	Relay *agentrelay.Store
	H     Host
	Hook  func(point, turnID string)
}

func (e Env) hookAt(point, turnID string) {
	if e.Hook != nil {
		e.Hook(point, turnID)
	}
}

const runUserPromptsSQL = `SELECT t.id, m.content FROM turns t JOIN messages m ON m.turn_id = t.id
		WHERE t.run_id = ? AND m.role = 'user' ORDER BY m.created_at, m.rowid`

var errSkip = errors.New("transcript import skipped")

type userRow struct {
	ID      string
	Content string
	Source  string
}

type unboundTurn struct {
	turn  TurnRow
	users []userRow
}

func (e Env) importExchange(ctx context.Context, bot BotRow, run RunRow, host, sid string, ex Exchange, key string, newest, baseline bool) (bool, error) {
	conv, err := db.EnsureConversationID(ctx, e.Store, bot.ID)
	if err != nil {
		return false, err
	}
	var added []string
	var turnID string
	err = e.Store.Write(ctx, func(q db.CoreConn) error {
		var txErr error
		added, turnID, txErr = e.importTx(ctx, q, conv, run, host, sid, ex, key, newest, baseline)
		return txErr
	})
	if errors.Is(err, errSkip) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, id := range added {
		e.H.MessageAdded(ctx, bot.ID, id)
	}
	e.H.TurnUpdated(ctx, turnID)
	return true, nil
}

func (e Env) importTx(ctx context.Context, q db.CoreConn, conv string, run RunRow, host, sid string, ex Exchange, key string, newest, baseline bool) ([]string, string, error) {
	prompt := strings.TrimSpace(ex.Prompt)
	prior, err := runUserPrompts(ctx, q, run.ID)
	if err != nil {
		return nil, "", err
	}
	for _, p := range prior {
		if strings.TrimSpace(p.content) != prompt {
			continue
		}
		bound, err := turnNativeID(ctx, q, p.turnID)
		if err != nil {
			return nil, "", err
		}
		replies, err := assistantContents(ctx, q, p.turnID)
		if err != nil {
			return nil, "", err
		}
		if bound == "" {
			break
		}
		if len(replies) > 0 || ex.Reply == nil {
			return nil, "", errSkip
		}
		status, err := turnStatus(ctx, q, p.turnID)
		if err != nil {
			return nil, "", err
		}
		e.hookAt("grok_transcript_after_replay_status_read", p.turnID)
		if status == "in_flight" {
			if _, err := turnctl.SetStatusOn(ctx, q, p.turnID, "in_flight", "completed", "grok chat_history.jsonl"); err != nil {
				return nil, "", err
			}
		}
		id, err := insertAssistant(ctx, q, conv, p.turnID, *ex.Reply)
		if err != nil {
			return nil, "", err
		}
		return []string{id}, p.turnID, nil
	}
	cands, err := unboundTurns(ctx, q, run.ID)
	if err != nil {
		return nil, "", err
	}
	matched := -1
	for i, c := range cands {
		if c.matches(ex.Prompt) {
			matched = i
			break
		}
	}
	if matched < 0 && newest {
		for i, c := range cands {
			if c.turn.Status == "in_flight" && c.turn.Origin == "external" && len(c.users) == 0 && c.turn.PromptText == nil {
				matched = i
				break
			}
		}
	}
	if baseline && matched < 0 {
		return nil, "", errSkip
	}
	var added []string
	var turnID string
	if matched >= 0 {
		t := cands[matched].turn
		if t.Status == "in_flight" {
			to := "completed_fallback"
			if ex.Reply != nil {
				to = "completed"
			}
			out, err := turnctl.SetStatusOn(ctx, q, t.ID, "in_flight", to, "grok chat_history.jsonl")
			if err != nil {
				return nil, "", err
			}
			if out.Kind != turnctl.Applied {
				return nil, "", errSkip
			}
		}
		for _, u := range cands[matched].users {
			if u.Source == "terminal_fallback" && strings.TrimSpace(u.Content) != prompt {
				if err := replaceUserContent(ctx, q, u.ID, ex.Prompt); err != nil {
					return nil, "", err
				}
				added = append(added, u.ID)
			}
		}
		if len(cands[matched].users) == 0 && t.PromptText == nil {
			id, err := e.relayedUser(ctx, q, conv, t.ID, run.ID, host, ex.Prompt)
			if err != nil {
				return nil, "", err
			}
			if id != "" {
				added = append(added, id)
			}
		}
		if ex.Reply != nil {
			replies, err := assistantRows(ctx, q, t.ID)
			if err != nil {
				return nil, "", err
			}
			e.hookAt("grok_transcript_after_reply_read", t.ID)
			switch {
			case len(replies) == 0:
				id, err := insertAssistant(ctx, q, conv, t.ID, *ex.Reply)
				if err != nil {
					return nil, "", err
				}
				added = append(added, id)
			case allTerminalFallback(replies):
				if t.Status == "completed_fallback" {
					if _, err := turnctl.SetStatusOn(ctx, q, t.ID, "completed_fallback", "completed", "grok chat_history.jsonl 取代備援回覆"); err != nil {
						return nil, "", err
					}
				}
				if err := replaceAssistant(ctx, q, replies[0].ID, *ex.Reply); err != nil {
					return nil, "", err
				}
				added = append(added, replies[0].ID)
			}
		}
		turnID = t.ID
	} else {
		tid := db.NewULID()
		status := "completed"
		if ex.Reply == nil {
			status = "completed_fallback"
		}
		now := db.Now()
		if _, err := q.ExecContext(ctx, `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at)
			VALUES (?,?,?,'external',?,'ok',?,?)`, tid, conv, run.ID, status, now, now); err != nil {
			return nil, "", err
		}
		orphans, err := orphanUsers(ctx, q, conv, run.StartedAt)
		if err != nil {
			return nil, "", err
		}
		if id, ok := firstMatch(orphans, ex.Prompt); ok {
			if _, err := q.ExecContext(ctx, `UPDATE messages SET turn_id = ?, updated_at = ? WHERE id = ?`, tid, db.Now(), id); err != nil {
				return nil, "", err
			}
			added = append(added, id)
		} else {
			id, err := e.relayedUser(ctx, q, conv, tid, run.ID, host, ex.Prompt)
			if err != nil {
				return nil, "", err
			}
			if id != "" {
				added = append(added, id)
			}
		}
		if ex.Reply != nil {
			id, err := insertAssistant(ctx, q, conv, tid, *ex.Reply)
			if err != nil {
				return nil, "", err
			}
			added = append(added, id)
		}
		turnID = tid
	}
	if _, err := q.ExecContext(ctx, `UPDATE turns SET native_session_id = ?, native_turn_id = ? WHERE id = ?`, sid, key, turnID); err != nil {
		return nil, "", err
	}
	return added, turnID, nil
}

func (c unboundTurn) matches(prompt string) bool {
	for _, u := range c.users {
		if PromptMatches(u.Content, prompt) {
			return true
		}
	}
	return c.turn.PromptText != nil && PromptMatches(*c.turn.PromptText, prompt)
}

func firstMatch(users []userRow, prompt string) (string, bool) {
	for _, u := range users {
		if PromptMatches(u.Content, prompt) {
			return u.ID, true
		}
	}
	return "", false
}

func allTerminalFallback(replies []userRow) bool {
	for _, r := range replies {
		if r.Source != "terminal_fallback" {
			return false
		}
	}
	return true
}

type priorPrompt struct {
	turnID  string
	content string
}

func runUserPrompts(ctx context.Context, q db.CoreConn, runID string) ([]priorPrompt, error) {
	rows, err := q.QueryContext(ctx, runUserPromptsSQL, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []priorPrompt
	for rows.Next() {
		var p priorPrompt
		if err := rows.Scan(db.StrictDests(&p.turnID, &p.content)...); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func turnNativeID(ctx context.Context, q db.CoreConn, turnID string) (string, error) {
	t, ok, err := TurnByID(ctx, q, turnID)
	if err != nil || !ok || t.NativeTurnID == nil {
		return "", err
	}
	return *t.NativeTurnID, nil
}

func turnStatus(ctx context.Context, q db.CoreConn, turnID string) (string, error) {
	t, _, err := TurnByID(ctx, q, turnID)
	return t.Status, err
}

func assistantContents(ctx context.Context, q db.CoreConn, turnID string) ([]string, error) {
	rows, err := assistantRows(ctx, q, turnID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Content)
	}
	return out, nil
}

func assistantRows(ctx context.Context, q db.CoreConn, turnID string) ([]userRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, content, source FROM messages WHERE turn_id = ? AND role = 'assistant'
		ORDER BY created_at DESC, rowid DESC`, turnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []userRow
	for rows.Next() {
		var r userRow
		if err := rows.Scan(db.StrictDests(&r.ID, &r.Content, &r.Source)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func unboundTurns(ctx context.Context, q db.CoreConn, runID string) ([]unboundTurn, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM turns WHERE run_id = ? AND native_turn_id IS NULL
		AND status IN ('in_flight','completed','completed_fallback') ORDER BY created_at, rowid`, runID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(db.StrictDests(&id)...); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []unboundTurn
	for _, id := range ids {
		t, _, err := TurnByID(ctx, q, id)
		if err != nil {
			return nil, err
		}
		users, err := userMessages(ctx, q, id)
		if err != nil {
			return nil, err
		}
		out = append(out, unboundTurn{turn: t, users: users})
	}
	return out, nil
}

func userMessages(ctx context.Context, q db.CoreConn, turnID string) ([]userRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, content, source FROM messages WHERE turn_id = ? AND role = 'user'
		ORDER BY created_at, rowid`, turnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []userRow
	for rows.Next() {
		var r userRow
		if err := rows.Scan(db.StrictDests(&r.ID, &r.Content, &r.Source)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func orphanUsers(ctx context.Context, q db.CoreConn, conv, since string) ([]userRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, content, source FROM messages WHERE conversation_id = ? AND turn_id IS NULL
		AND role = 'user' AND created_at >= ? ORDER BY created_at, rowid`, conv, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []userRow
	for rows.Next() {
		var r userRow
		if err := rows.Scan(db.StrictDests(&r.ID, &r.Content, &r.Source)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (e Env) importScheduled(ctx context.Context, bot BotRow, ex Exchange) (bool, error) {
	conv, err := db.EnsureConversationID(ctx, e.Store, bot.ID)
	if err != nil {
		return false, err
	}
	at := ""
	if ex.At != nil {
		at = *ex.At
	}
	content := transcriptread.ScheduledContent(ex.Prompt, ex.ScheduledTaskID, at)
	var inserted *db.Message
	err = e.Store.Write(ctx, func(q db.CoreConn) error {
		exists, err := queryOne(ctx, q, `SELECT 1 FROM messages WHERE conversation_id = ? AND role = 'system' AND content = ? LIMIT 1`, []any{conv, content}, new(int))
		if err != nil || exists {
			return err
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, Role: "system", Content: content, Source: "transcript"})
		if err != nil {
			return err
		}
		inserted = &m
		return nil
	})
	if err != nil || inserted == nil {
		return false, err
	}
	e.H.MessageAdded(ctx, bot.ID, inserted.ID)
	return true, nil
}

func insertAssistant(ctx context.Context, q db.CoreConn, conv, turnID, content string) (string, error) {
	tid := turnID
	m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, TurnID: &tid, Role: "assistant", Content: content, Source: "transcript"})
	return m.ID, err
}

func (e Env) relayedUser(ctx context.Context, q db.CoreConn, conv, turnID, runID, host, prompt string) (string, error) {
	if turnclose.IsDaemonNotice(prompt) {
		return "", nil
	}
	var fromBot *string
	var fromTurn *ports.TurnID
	if rel, ok := e.Relay.ClaimRelayed(host, runID, prompt); ok {
		b := rel.FromBot
		fromBot = &b
		fromTurn = rel.FromTurn
	}
	msg, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, TurnID: &turnID, Role: "user", Content: prompt, Source: "transcript", RelayFrom: fromBot})
	if err != nil {
		return "", err
	}
	if err := messages.MarkRelayTurn(ctx, q, msg.ID, fromTurn); err != nil {
		return "", err
	}
	return msg.ID, nil
}

func replaceUserContent(ctx context.Context, q db.CoreConn, id, content string) error {
	_, err := q.ExecContext(ctx, `UPDATE messages SET content = ?, source = 'transcript', updated_at = ? WHERE id = ?`, content, db.Now(), id)
	return err
}

func replaceAssistant(ctx context.Context, q db.CoreConn, id, content string) error {
	_, err := q.ExecContext(ctx, `UPDATE messages SET content = ?, source = 'transcript', incomplete = 0, terminal_snapshot = NULL, updated_at = ? WHERE id = ?`, content, db.Now(), id)
	return err
}
