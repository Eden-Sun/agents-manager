package rewind

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	rw "github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
)

const (
	sessionOf  = "COALESCE(t.native_session_id, r.native_session_id)"
	ctrlCHint  = "Press Ctrl-C again to exit"
	noteFormat = "已倒回到這則之前：「%s」。之後的 %d 則不在對話脈絡裡了（紀錄保留）。"
)

type Deps struct {
	Store         *db.CoreStore
	Locks         ports.BotLock
	PaneFor       func(ctx context.Context, run db.Run) (rw.Pane, error)
	Emit          func(ctx context.Context, kind string, payload map[string]any)
	Timing        rw.Timing
	BeforeRestore func()
}

type Result struct {
	MessageID   string
	Text        string
	Hidden      int64
	PaneCleared bool
}

type Runner struct {
	d Deps
}

func New(d Deps) *Runner {
	return &Runner{d: d}
}

type userRow struct {
	content string
	turnID  *string
	session *string
	prompt  *string
}

func notFound(what string) error {
	return &ports.LcError{Kind: ports.LcNotFound, Body: map[string]any{"error": "not_found", "what": what}}
}

func upstream(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Body: map[string]any{"error": "upstream", "message": err.Error()}, Cause: err}
}

func (r *Runner) Rewind(ctx context.Context, botID, messageID string, pane rw.Pane, clear *string) (Result, error) {
	var bot db.Bot
	if err := r.d.Store.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](ctx, q, botID)
		if err != nil {
			return err
		}
		if b == nil || b.DeletedAt != nil {
			return notFound("bot")
		}
		bot = *b
		return nil
	}); err != nil {
		return Result{}, err
	}
	agyBot := bot.Kind == "agy"
	if !(kinds.Harness(bot.Kind) == "claude" || (agyBot && bot.InjectHooks == 1)) {
		return Result{}, ports.NewLcConflict("unsupported_kind", map[string]any{"message": "只有 claude 與 AG Man 啟動的 agy 能倒回：codex／grok 沒有對應的倒回，匯入的 agy 也不行。"})
	}
	if err := lcaux.RefuseDefaultSession(bot); err != nil {
		return Result{}, err
	}
	conv, err := db.EnsureConversationID(ctx, r.d.Store, bot.ID)
	if err != nil {
		return Result{}, upstream(err)
	}
	guard, err := r.d.Locks.LockBot(ctx, ports.BotID(botID))
	if err != nil {
		return Result{}, err
	}
	defer guard.Unlock()
	return r.locked(ctx, bot, conv, agyBot, messageID, pane, clear)
}

func (r *Runner) locked(ctx context.Context, bot db.Bot, conv string, agyBot bool, messageID string, pane rw.Pane, clear *string) (Result, error) {
	var (
		msg            db.Message
		run            db.Run
		target         string
		skip           int
		currentSession *string
		expected       int
		dropped        bool
		unique         bool
	)
	err := r.d.Store.Read(func(q db.CoreConn) error {
		m, err := db.Fetch[db.Message](ctx, q, messageID)
		if err != nil {
			return err
		}
		if m == nil || m.ConversationID != conv {
			return notFound("message")
		}
		msg = *m
		if msg.Role != "user" {
			return ports.NewLcConflict("not_a_user_message", map[string]any{"message": "只能倒回到一則使用者訊息。"})
		}
		if msg.RewoundAt != nil {
			return ports.NewLcConflict("already_rewound", map[string]any{"message": "這一則已經倒回掉了。"})
		}
		var promptText *string
		if msg.TurnID != nil && (msg.SentVia == nil || *msg.SentVia != "supplement") {
			if promptText, err = scalarText(ctx, q, "SELECT prompt_text FROM turns WHERE id = ?", *msg.TurnID); err != nil {
				return err
			}
		}
		target = composeTarget(msg.Content, promptText, messages.ParseReplyQuote(msg.ReplyQuoteJSON))

		active, err := db.ActiveRun(ctx, q, bot.ID)
		if err != nil {
			return err
		}
		if active != nil {
			currentSession = active.NativeSessionID
		}
		later, err := laterUserMessages(ctx, q, conv, msg.ID)
		if err != nil {
			return err
		}
		for _, l := range later {
			same := rw.SameFirstLine(l.content, target)
			if agyBot {
				same = rw.AgySentMatches(nonBlankOr(l.prompt, l.content), target)
			}
			if !same || (agyBot && !sameSession(l.session, currentSession)) {
				continue
			}
			if skippable, err := skipForDelivery(ctx, q, l.turnID); err != nil {
				return err
			} else if skippable {
				continue
			}
			skip++
		}

		if active == nil {
			return ports.NewLcConflict("not_running", map[string]any{"message": "bot 沒在跑。"})
		}
		run = *active
		busy, err := busyReason(ctx, q, bot.ID, run)
		if err != nil {
			return err
		}
		if busy != "" {
			return ports.NewLcConflict("not_idle", map[string]any{"busy": busy, "message": "它正在忙，等這一回合結束再倒回。"})
		}
		if agyBot {
			if currentSession == nil {
				return ports.NewLcConflict(string(rw.NotInMenu), map[string]any{"message": "這顆 agy 還沒有 session id，無法確認選單上的是哪一段對話，沒有倒回。"})
			}
			var targetSession *string
			if msg.TurnID != nil {
				if targetSession, err = scalarText(ctx, q, "SELECT "+sessionOf+" FROM turns t LEFT JOIN runs r ON r.id = t.run_id WHERE t.id = ?", *msg.TurnID); err != nil {
					return err
				}
			}
			if !sameSession(targetSession, currentSession) {
				return ports.NewLcConflict(string(rw.NotInMenu), map[string]any{"message": "這則是較早那段 agy 對話的，目前選單上沒有它，沒有倒回。"})
			}
			if expected, err = agyExpectedMatches(ctx, q, conv, target, *currentSession); err != nil {
				return err
			}
		} else if msg.TurnID != nil {
			const matchesRun = `SELECT COUNT(*) FROM turns t LEFT JOIN runs r ON r.id=t.run_id
 WHERE t.id=? AND t.conversation_id=? AND (t.run_id IS NULL OR r.bot_id=?)
 AND CASE WHEN ` + sessionOf + ` IS NULL THEN t.run_id IS NULL OR t.run_id=?
 ELSE ` + sessionOf + `=? END`
			matches, err := scalarInt(ctx, q, matchesRun, *msg.TurnID, conv, bot.ID, run.ID, currentSession)
			if err != nil {
				return err
			}
			if matches != 1 {
				return ports.NewLcConflict(string(rw.NotInMenu), map[string]any{"message": "無法確認這則訊息屬於目前的對話，沒有倒回。"})
			}
			if dropped, err = turnDropped(ctx, q, *msg.TurnID); err != nil {
				return err
			}
		}
		unique, err = uniqueTarget(ctx, q, conv, target)
		return err
	})
	if err != nil {
		return Result{}, err
	}

	if pane == nil {
		if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
			return Result{}, ports.NewLcConflict("no_pane", map[string]any{"message": "這個 run 沒有 pane。"})
		}
		if pane, err = r.d.PaneFor(ctx, run); err != nil {
			return Result{}, upstream(err)
		}
	}
	if err := r.markPaneTyped(ctx, run.ID); err != nil {
		return Result{}, upstream(err)
	}
	if clear != nil {
		if err := r.clearComposer(pane, bot.Kind, *clear); err != nil {
			return Result{}, err
		}
	}

	drv := &rw.Driver{Pane: pane, Timing: r.d.Timing, BeforeRestore: r.d.BeforeRestore}
	restored := &rw.Next{Target: target, Skip: skip}
	var done rw.Done
	var fail *rw.Fail
	if agyBot {
		done, fail = drv.AgyDrive(target, skip, expected)
	} else {
		done, fail = drv.DriveWithIdentity(target, skip, unique)
	}
	if fail != nil && dropped && (fail.Kind == rw.NotInMenu || fail.Kind == rw.ComposerBusy) {
		var next *rw.Next
		if err := r.d.Store.Read(func(q db.CoreConn) error {
			var err error
			next, err = nextInContext(ctx, q, conv, msg.ID)
			return err
		}); err != nil {
			return Result{}, upstream(err)
		}
		restored = next
		done, fail = drv.RewindDropped(target, next)
		if fail == nil {
			slog.Info("rewind: the target was interrupted before any output and never stayed in the context", "bot", bot.Name)
		}
	}
	if fail != nil {
		return Result{}, rewindFailed(bot.Name, pane, bot.Kind, fail)
	}

	now := db.Now()
	var hidden int64
	if err := r.d.Store.Write(ctx, func(q db.CoreConn) error {
		n, err := markRewound(ctx, q, conv, msg.ID, now)
		if err != nil {
			return err
		}
		hidden = n
		note := fmt.Sprintf(noteFormat, rw.Preview(msg.Content, 40), hidden)
		_, err = messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, Role: "system", Content: note, Source: "system"})
		return err
	}); err != nil {
		return Result{}, ports.NewLcUncommitted("rewind_marks_uncommitted", run.ID, "已經倒回了，但對話紀錄沒標記成功；重新整理後被倒掉的訊息可能還顯示著", err.Error())
	}
	r.d.Emit(ctx, "messages_rewound", map[string]any{"bot_id": bot.ID, "message_id": msg.ID, "rewound_at": now})
	slog.Info("rewound the conversation", "bot", bot.Name, "hidden", hidden, "pane_cleared", done.PaneCleared)
	if !agyBot && restored != nil {
		rw.AnchorRecord(ctx, r.d.Store, bot, run, restored.Target, restored.Skip)
	}
	return Result{MessageID: msg.ID, Text: msg.Content, Hidden: hidden, PaneCleared: done.PaneCleared}, nil
}

func (r *Runner) markPaneTyped(ctx context.Context, runID string) error {
	return r.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET pane_typed = 1 WHERE id = ?", runID)
		return err
	})
}

func composeTarget(content string, promptText *string, quoted *messages.ReplyQuote) string {
	if promptText != nil && strings.TrimSpace(*promptText) != "" {
		return *promptText
	}
	if quoted == nil {
		return content
	}
	lines := strings.Split(quoted.Quote, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	who := "your"
	if quoted.Who == "user" {
		who = "my"
	}
	return fmt.Sprintf("Re %s %s msg:\n%s\n\n%s", who, quoted.When, strings.Join(lines, "\n"), content)
}

func nonBlankOr(p *string, fallback string) string {
	if p != nil && strings.TrimSpace(*p) != "" {
		return *p
	}
	return fallback
}

func sameSession(a, current *string) bool {
	return a != nil && current != nil && *a == *current
}

func scanUserRow(rows *sql.Rows) (userRow, error) {
	var u userRow
	err := rows.Scan(db.StrictDests(&u.content, &u.turnID, &u.session, &u.prompt)...)
	return u, err
}

func laterUserMessages(ctx context.Context, q db.CoreConn, conv, messageID string) ([]userRow, error) {
	return queryRows(ctx, q, fmt.Sprintf(`SELECT m.content, m.turn_id, %s, t.prompt_text FROM messages m
		LEFT JOIN turns t ON t.id = m.turn_id LEFT JOIN runs r ON r.id = t.run_id
		WHERE m.conversation_id = ? AND m.role = 'user' AND m.rewound_at IS NULL
		AND m.rowid > (SELECT rowid FROM messages WHERE id = ?) ORDER BY m.rowid`, sessionOf),
		[]any{conv, messageID}, scanUserRow)
}

func skipForDelivery(ctx context.Context, q db.CoreConn, turnID *string) (bool, error) {
	if turnID == nil {
		return false, nil
	}
	return neverDelivered(ctx, q, *turnID)
}

func neverDelivered(ctx context.Context, q db.CoreConn, turnID string) (bool, error) {
	status, err := scalarText(ctx, q, "SELECT status || ',' || delivery FROM turns WHERE id = ?", turnID)
	if err != nil || status == nil {
		return false, err
	}
	return *status == "failed,failed", nil
}

func turnDropped(ctx context.Context, q db.CoreConn, turnID string) (bool, error) {
	status, err := scalarText(ctx, q, "SELECT status FROM turns WHERE id = ?", turnID)
	if err != nil || status == nil || *status != "failed" {
		return false, err
	}
	replies, err := scalarInt(ctx, q, "SELECT COUNT(*) FROM messages WHERE turn_id = ? AND role = 'assistant'", turnID)
	return replies == 0, err
}

func nextInContext(ctx context.Context, q db.CoreConn, conv, messageID string) (*rw.Next, error) {
	later, err := queryRows(ctx, q, `SELECT content, turn_id, NULL, NULL FROM messages WHERE conversation_id = ? AND role = 'user'
		AND rewound_at IS NULL AND rowid > (SELECT rowid FROM messages WHERE id = ?) ORDER BY rowid`,
		[]any{conv, messageID}, scanUserRow)
	if err != nil {
		return nil, err
	}
	for i, l := range later {
		if l.turnID != nil {
			dropped, err := turnDropped(ctx, q, *l.turnID)
			if err != nil {
				return nil, err
			}
			if dropped {
				continue
			}
		}
		skip := 0
		for _, c := range later[i+1:] {
			if !rw.SameFirstLine(c.content, l.content) {
				continue
			}
			nd, err := skipForDelivery(ctx, q, c.turnID)
			if err != nil {
				return nil, err
			}
			if !nd {
				skip++
			}
		}
		return &rw.Next{Target: l.content, Skip: skip}, nil
	}
	return nil, nil
}

func agyExpectedMatches(ctx context.Context, q db.CoreConn, conv, target, session string) (int, error) {
	rows, err := queryRows(ctx, q, fmt.Sprintf(`SELECT m.content, m.turn_id, %s, t.prompt_text FROM messages m
		LEFT JOIN turns t ON t.id = m.turn_id LEFT JOIN runs r ON r.id = t.run_id
		WHERE m.conversation_id = ? AND m.role = 'user' AND m.rewound_at IS NULL`, sessionOf),
		[]any{conv}, scanUserRow)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, row := range rows {
		if !sameSession(row.session, &session) || !rw.AgySentMatches(nonBlankOr(row.prompt, row.content), target) {
			continue
		}
		nd, err := skipForDelivery(ctx, q, row.turnID)
		if err != nil {
			return 0, err
		}
		if !nd {
			n++
		}
	}
	return n, nil
}

func uniqueTarget(ctx context.Context, q db.CoreConn, conv, target string) (bool, error) {
	rows, err := queryRows(ctx, q, `SELECT m.content, m.turn_id, NULL, t.prompt_text FROM messages m LEFT JOIN turns t ON t.id = m.turn_id
		WHERE m.conversation_id = ? AND m.role = 'user'`, []any{conv}, scanUserRow)
	if err != nil {
		return false, err
	}
	n := 0
	for _, row := range rows {
		if rw.SameFirstLine(row.content, target) || (row.prompt != nil && rw.SameFirstLine(*row.prompt, target)) {
			n++
		}
	}
	return n == 1, nil
}

func markRewound(ctx context.Context, q db.CoreConn, conv, messageID, now string) (int64, error) {
	res, err := q.ExecContext(ctx, `UPDATE messages SET rewound_at = ?
		WHERE conversation_id = ? AND rewound_at IS NULL
		AND NOT (id LIKE 'call:%' AND json_valid(content) AND json_extract(content, '$.open') = 1)
		AND rowid >= (SELECT rowid FROM messages WHERE id = ?)`, now, conv, messageID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func busyReason(ctx context.Context, q db.CoreConn, botID string, run db.Run) (string, error) {
	switch {
	case run.State != "running":
		return "not_running", nil
	case run.AgentStatus == "working" || run.AgentStatus == "blocked":
		return run.AgentStatus, nil
	case run.AgentStatus != "idle":
		return "unknown_status", nil
	}
	inFlight, err := db.InFlightTurn(ctx, q, run.ID)
	if err != nil {
		return "", err
	}
	if inFlight != nil {
		return "turn_in_flight", nil
	}
	queued, err := db.QueuedTurnForBot(ctx, q, botID)
	if err != nil {
		return "", err
	}
	if queued != nil {
		return "queued_turn", nil
	}
	return "", nil
}

func rewindFailed(bot string, pane rw.Pane, kind string, f *rw.Fail) error {
	var draft any
	if f.Kind == rw.ComposerBusy {
		if s, err := pane.Read(); err == nil {
			if kind == "agy" {
				if t, ok := rw.AgyComposerText(s); ok {
					draft = t
				}
			} else if t, ok := composer.ComposerTextWhole(kind, s); ok {
				draft = t
			}
		}
	}
	draftChars := 0
	if s, ok := draft.(string); ok {
		draftChars = utf8.RuneCountInString(s)
	}
	slog.Warn("rewind did not happen", "bot", bot, "reason", string(f.Kind), "composer_present", draft != nil, "composer_chars", draftChars)
	if f.Kind == rw.PaneUnavailable {
		return upstream(errors.New(f.Message()))
	}
	return ports.NewLcConflict(string(f.Kind), map[string]any{"message": f.Message(), "draft": draft})
}

func (r *Runner) clearComposer(pane rw.Pane, kind, expect string) error {
	if kind == "agy" {
		return r.clearComposerAgy(pane, expect)
	}
	s, err := pane.Read()
	if err != nil {
		return upstream(err)
	}
	if rw.InRewindUI(s) {
		return uiBusy()
	}
	text, has := composer.ComposerTextWhole(kind, s)
	if !has {
		return nil
	}
	if !rw.SameComposer(text, expect) {
		return composerChanged(text)
	}
	if err := pane.SendKeys([]string{"ctrl+c"}); err != nil {
		return upstream(err)
	}
	cleared, err := r.waitScreen(pane, r.d.Timing.ClearWait, func(s string) bool {
		_, has := composer.ComposerTextWhole(kind, s)
		return !has
	})
	if err != nil {
		return upstream(err)
	}
	if !cleared {
		return ports.NewLcConflict(string(rw.ComposerBusy), map[string]any{"message": "按了 ctrl+c，終端輸入列還是有字，沒有倒回。"})
	}
	if _, err := r.waitScreen(pane, r.d.Timing.HintWait, func(s string) bool {
		return !strings.Contains(s, ctrlCHint)
	}); err != nil {
		return upstream(err)
	}
	return nil
}

func (r *Runner) clearComposerAgy(pane rw.Pane, expect string) error {
	s, err := pane.Read()
	if err != nil {
		return upstream(err)
	}
	if rw.AgyUIOpen(s) {
		return uiBusy()
	}
	view := rw.AgyComposerOf(s)
	if view == nil {
		return nil
	}
	if !rw.SameComposer(view.Text, expect) {
		return composerChanged(view.Text)
	}
	ok, fail := (&rw.Driver{Pane: pane, Timing: r.d.Timing}).AgyClearAll(view.Lines)
	if fail != nil {
		return upstream(errors.New(fail.Message()))
	}
	if !ok {
		return ports.NewLcConflict(string(rw.ComposerBusy), map[string]any{"message": "輸入列沒有清乾淨，沒有倒回。"})
	}
	return nil
}

func uiBusy() error {
	return ports.NewLcConflict(string(rw.UiBusy), map[string]any{"message": (&rw.Fail{Kind: rw.UiBusy}).Message()})
}

func composerChanged(draft string) error {
	return ports.NewLcConflict("composer_changed", map[string]any{"message": "終端輸入列裡的字跟剛才不一樣了，沒有動它；再按一次倒回看看現在是什麼。", "draft": draft})
}

func (r *Runner) waitScreen(pane rw.Pane, timeout time.Duration, ok func(string) bool) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		s, err := pane.Read()
		if err != nil {
			return false, err
		}
		if ok(s) {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
		time.Sleep(r.d.Timing.Poll)
	}
}

func scalarText(ctx context.Context, q db.CoreConn, query string, args ...any) (*string, error) {
	rows, err := queryRows(ctx, q, query, args, func(rows *sql.Rows) (sql.NullString, error) {
		var v sql.NullString
		err := rows.Scan(db.StrictDests(&v)...)
		return v, err
	})
	if err != nil || len(rows) == 0 || !rows[0].Valid {
		return nil, err
	}
	return &rows[0].String, nil
}

func scalarInt(ctx context.Context, q db.CoreConn, query string, args ...any) (int, error) {
	rows, err := queryRows(ctx, q, query, args, func(rows *sql.Rows) (int, error) {
		var v int
		err := rows.Scan(&v)
		return v, err
	})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return rows[0], nil
}

func queryRows[T any](ctx context.Context, q db.CoreConn, query string, args []any, scan func(*sql.Rows) (T, error)) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
