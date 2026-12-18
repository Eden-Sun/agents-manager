package agyinsert

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/delivertext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const ConfirmedNote = "剛才那則補充確認送達：agy 已經收到。"

type Held struct {
	mu   sync.Mutex
	runs map[ports.RunID]string
}

func NewHeld() *Held { return &Held{runs: map[ports.RunID]string{}} }

func heldCode(why string) string {
	switch why {
	case "statusline_not_waiting", "foreground_busy", "newer_hook", "transcript_grew", "screen_moving", "herdr_not_idle":
		return "working"
	case "shortcuts_help_open", "quota_menu_open", "feedback_survey_open", "composer_not_empty", "composer_busy", "pane_not_ready":
		return "terminal_input"
	case "herdr_unreadable", "no_pane", "host_unreachable", "pane_unreadable", "composer_unreadable":
		return "terminal_unreadable"
	case "hooks_unavailable", "transcript_unreadable":
		return why
	}
	return "checking"
}

func (h *Held) Note(run ports.RunID, why *string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	before, had := h.runs[run]
	if why == nil {
		delete(h.runs, run)
		return had
	}
	code := heldCode(*why)
	h.runs[run] = code
	return !had || before != code
}

func (h *Held) Code(run ports.RunID) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	code, ok := h.runs[run]
	return code, ok
}

func (h *Held) RetainRuns(active []ports.RunID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id := range h.runs {
		if !slices.Contains(active, id) {
			delete(h.runs, id)
		}
	}
}

func same(a, b string) bool {
	norm := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n") }
	return norm(a) == norm(b)
}

type steer struct{ requestID, turnID string }

func matching(ctx context.Context, q db.CoreConn, bot ports.BotID, run ports.RunID, input string) ([]steer, error) {
	rows, err := q.QueryContext(ctx, "SELECT s.client_request_id, t.id, m.content, m.attachments_json, m.reply_quote_json FROM codex_steers s\n"+
		"           JOIN turns t ON t.id = s.turn_id JOIN messages m ON m.id = s.message_id\n"+
		"          WHERE s.bot_id = ? AND t.run_id = ? AND t.status = 'in_flight' AND s.delivery NOT IN ('ok','unverified')", string(bot), string(run))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []steer
	for rows.Next() {
		var s steer
		var content string
		var files, reply *string
		if err := rows.Scan(db.StrictDests(&s.requestID, &s.turnID, &content, &files, &reply)...); err != nil {
			return nil, err
		}
		if slices.ContainsFunc(delivertext.Candidates(content, files, reply), func(t string) bool { return same(t, input) }) {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}

func conversationOf(ctx context.Context, q db.CoreConn, turn string) (string, error) {
	rows, err := q.QueryContext(ctx, "SELECT conversation_id FROM turns WHERE id = ?", turn)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var conversation string
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return "", err
		}
		return "", sql.ErrNoRows
	}
	if err := rows.Scan(db.StrictDests(&conversation)...); err != nil {
		return "", err
	}
	return conversation, rows.Err()
}

func ConfirmByInput(ctx context.Context, store *db.CoreStore, bot ports.BotID, run ports.RunID, input string) (*db.Message, error) {
	var matched []steer
	if err := store.Read(func(q db.CoreConn) (err error) {
		matched, err = matching(ctx, q, bot, run, input)
		return err
	}); err != nil {
		return nil, err
	}
	if len(matched) != 1 {
		return nil, nil
	}
	var note *db.Message
	err := store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, "UPDATE codex_steers SET delivery = 'ok' WHERE bot_id = ? AND client_request_id = ? AND delivery NOT IN ('ok','unverified')", string(bot), matched[0].requestID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		conversation, err := conversationOf(ctx, q, matched[0].turnID)
		if err != nil {
			return err
		}
		msg, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conversation, TurnID: &matched[0].turnID, Role: "system", Content: ConfirmedNote, Source: "system"})
		note = &msg
		return err
	})
	if err != nil {
		return nil, err
	}
	return note, nil
}
