package turnclose

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/loginline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type StatusEmitter interface {
	EmitBotStatus(ctx context.Context, bot ports.BotID)
}

func EndCompacting(ctx context.Context, marks *compacting.Tracker, events StatusEmitter, run ports.RunID, bot ports.BotID) {
	if marks.End(run) {
		events.EmitBotStatus(ctx, bot)
	}
}

func LoginAfterReply(ctx context.Context, svc ports.TurnCloseServices, kind string, bot ports.BotID, reply string, fence *ports.HostFence) error {
	if !loginline.HasLoginPrompt(kind) {
		return nil
	}
	if loginline.IsAuthFailure(kind, reply) {
		return svc.TurnCloseAuthFailure(ctx, bot, fence)
	}
	if strings.TrimSpace(reply) != "" {
		return svc.TurnCloseOK(ctx, bot, fence)
	}
	return nil
}

func ClearCodexLimitAfterReply(ctx context.Context, svc ports.TurnCloseServices, kind string, bot ports.BotID, reply string) error {
	if kind == "codex" && strings.TrimSpace(reply) != "" {
		return svc.TurnCloseClearLimit(ctx, bot)
	}
	return nil
}

func RelaySource(ctx context.Context, q db.CoreConn, relays *agentrelay.Store, run *db.Run, echo string) *agentrelay.Relayed {
	if run == nil {
		return nil
	}
	host, err := db.BotHost(ctx, q, run.BotID)
	if err != nil {
		return nil
	}
	from, ok := relays.ClaimRelayed(host, run.ID, echo)
	if !ok {
		return nil
	}
	return &from
}

func IsDaemonNotice(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), "[daemon ")
}

func InsertUserEcho(ctx context.Context, q db.CoreConn, relays *agentrelay.Store, run *db.Run, conversationID, turnID, text, source string) (db.Message, error) {
	if IsDaemonNotice(text) {
		return db.Message{}, nil
	}
	m := messages.NewMessage{ConversationID: conversationID, TurnID: &turnID, Role: "user", Content: text, Source: source}
	var fromTurn *string
	if from := RelaySource(ctx, q, relays, run, text); from != nil {
		m.RelayFrom, fromTurn = &from.FromBot, from.FromTurn
	}
	msg, err := messages.InsertTx(ctx, q, m)
	if err != nil {
		return db.Message{}, err
	}
	return msg, messages.MarkRelayTurn(ctx, q, msg.ID, fromTurn)
}

func InsertExternalTurn(ctx context.Context, q db.CoreConn, turnID, conversationID, runID string, submitEventID *string) error {
	_, err := q.ExecContext(ctx, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, claude_submit_event_id)\n"+
		"         VALUES (?,?,?,'external','in_flight','ok',?,?)", turnID, conversationID, runID, db.Now(), submitEventID)
	return err
}

func SenderTurnAt(ctx context.Context, q db.CoreConn, bot ports.BotID, at string) (*string, error) {
	rows, err := q.QueryContext(ctx, "SELECT t.id FROM turns t\n"+
		"           JOIN conversations c ON c.id = t.conversation_id\n"+
		"          WHERE c.bot_id = ?1\n"+
		"            AND t.status <> 'queued'\n"+
		"            AND julianday(COALESCE(t.delivered_at, t.created_at)) <= julianday(?2)\n"+
		"            AND (t.completed_at IS NULL OR julianday(t.completed_at) >= julianday(?2))\n"+
		"          ORDER BY COALESCE(t.delivered_at, t.created_at) DESC, t.rowid DESC LIMIT 1", bot, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var id string
	if err := rows.Scan(db.StrictDests(&id)...); err != nil {
		return nil, err
	}
	return &id, rows.Err()
}
