package agyinsert

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	deliv "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	Recheck      = 15 * time.Second
	screenSettle = 800 * time.Millisecond
	UnknownNote  = "剛才那則補充可能已經打進 agy 的終端，但證不出它有沒有收到；不會自動重送，請到終端確認。"
)

type Pane interface {
	ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error)
}

type Busy interface {
	WaitingReportedAt(run ports.RunID, turn ports.TurnID) (reportedAt int64, waiting bool)
	Restore(ctx context.Context, run db.Run) error
	NoteInserted(run ports.RunID)
}

type Host interface {
	CollectHooks(ctx context.Context, bot ports.BotID) (bool, error)
	BotHost(ctx context.Context, bot ports.BotID) (string, error)
	LastWrite(ctx context.Context, run db.Run, host string) (int64, bool)
	PaneReadyForPrompt(ctx context.Context, bot db.Bot, run db.Run, conversationID string) error
	PaneFor(ctx context.Context, run db.Run) (Pane, error)
	PaneAgentIdle(ctx context.Context, run db.Run, pane string) (bool, error)
	DeliverQueued(ctx context.Context, pane Pane, run db.Run, bot db.Bot, text string) (deliv.Delivered, error)
	NeverApplied(err error) bool
	StatusChanged(ctx context.Context, bot ports.BotID)
	ScheduleFlushRetry(bot ports.BotID, after time.Duration)
	MessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	TurnChanged(ctx context.Context, turn ports.TurnID)
	Emit(ctx context.Context, kind string, payload map[string]any)
}

type Deps struct {
	Store       *db.CoreStore
	Clock       ports.Clock
	Held        *Held
	Busy        Busy
	Host        Host
	AgyDialog   func(screen string) (reason string, ok bool)
	Recognizers deliv.Recognizers
	OnRace      func(point, botID string)
}

type steerKey struct {
	bot       string
	requestID string
}

type Inserter struct {
	d            Deps
	mu           sync.Mutex
	inserting    map[ports.RunID]ports.TurnID
	neverApplied map[steerKey]struct{}
}

func NewInserter(d Deps) (*Inserter, error) {
	if d.Store == nil || d.Clock == nil || d.Held == nil || d.Busy == nil || d.Host == nil || d.AgyDialog == nil {
		return nil, errors.New("agyinsert: Store、Clock、Held、Busy、Host、AgyDialog 皆必要")
	}
	return &Inserter{
		d:            d,
		inserting:    map[ports.RunID]ports.TurnID{},
		neverApplied: map[steerKey]struct{}{},
	}, nil
}

func (in *Inserter) markNeverApplied(key steerKey) {
	in.mu.Lock()
	in.neverApplied[key] = struct{}{}
	in.mu.Unlock()
}

func (in *Inserter) isNeverApplied(key steerKey) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	_, ok := in.neverApplied[key]
	return ok
}

func (in *Inserter) clearNeverApplied(key steerKey) {
	in.mu.Lock()
	delete(in.neverApplied, key)
	in.mu.Unlock()
}

func (in *Inserter) race(point, bot string) {
	if in.d.OnRace != nil {
		in.d.OnRace(point, bot)
	}
}

func (in *Inserter) begin(run ports.RunID, turn ports.TurnID) func() {
	in.mu.Lock()
	in.inserting[run] = turn
	in.mu.Unlock()
	return func() {
		in.mu.Lock()
		delete(in.inserting, run)
		in.mu.Unlock()
	}
}

func (in *Inserter) insertingTurn(run ports.RunID) (ports.TurnID, bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	t, ok := in.inserting[run]
	return t, ok
}

func (in *Inserter) IsInserting(run ports.RunID) bool {
	_, ok := in.insertingTurn(run)
	return ok
}

func (in *Inserter) noteHeld(ctx context.Context, run db.Run, why *string) {
	if in.d.Held.Note(ports.RunID(run.ID), why) {
		in.d.Host.StatusChanged(ctx, ports.BotID(run.BotID))
	}
}

func (in *Inserter) atRest(screen string) (string, bool) {
	if in.d.Recognizers.BoxState("agy", screen) != composer.BoxEmpty || tuiprompts.AwaitsMenuChoice(screen) {
		return "composer_not_empty", false
	}
	if agyscreen.ForegroundBusy(screen) {
		return "foreground_busy", false
	}
	return "", true
}

func (in *Inserter) Refuses(run ports.RunID, screen string) (string, bool) {
	turn, ok := in.insertingTurn(run)
	if !ok {
		return "", false
	}
	if why, rest := in.atRest(screen); !rest {
		return why, true
	}
	if _, waiting := in.d.Busy.WaitingReportedAt(run, turn); !waiting {
		return "statusline_not_waiting", true
	}
	return "", false
}

func (in *Inserter) ScreenRefusal(run ports.RunID, screen string) (string, bool) {
	if agyscreen.ShortcutsHelpOpen(screen) {
		return "shortcuts_help_open", true
	}
	if agyscreen.QuotaMenuOpen(screen) {
		return "quota_menu_open", true
	}
	if agyscreen.FeedbackSurveyOpen(screen) {
		return "feedback_survey_open", true
	}
	if reason, ok := in.d.AgyDialog(screen); ok {
		return reason, true
	}
	return in.Refuses(run, screen)
}

func (in *Inserter) RefuseBeforeTyping(ctx context.Context, _ deliv.Typist, run db.Run, pane, screen string) (string, bool) {
	turn, ok := in.insertingTurn(ports.RunID(run.ID))
	if !ok {
		return "", false
	}
	if why, refused := in.ScreenRefusal(ports.RunID(run.ID), screen); refused {
		return why, true
	}
	idle, err := in.d.Host.PaneAgentIdle(ctx, run, pane)
	if err != nil {
		return "herdr_unreadable", true
	}
	if !idle {
		return "herdr_not_idle", true
	}
	reported, waiting := in.d.Busy.WaitingReportedAt(ports.RunID(run.ID), turn)
	if !waiting {
		return "statusline_not_waiting", true
	}
	in.race("agy_insert_refuse_waiting", run.BotID)
	if why := in.quietSince(ctx, run, reported); why != "" {
		return why, true
	}
	if why := in.unchanged(ctx, run, string(turn)); why != "" {
		return why, true
	}
	return "", false
}

const workedSinceSQL = "SELECT json_extract(body_json, '$.received_at') FROM hook_events\n" +
	"          WHERE bot_id = ? AND provider = 'agy'\n" +
	"            AND COALESCE(json_extract(body_json, '$.payload.hookEventName'), json_extract(body_json, '$.payload.hook_event_name')) IN ('PreInvocation','PreToolUse','PostToolUse')\n" +
	"            AND COALESCE(json_extract(body_json, '$.payload.conversationId'), json_extract(body_json, '$.payload.conversation_id')) = ?\n" +
	"          ORDER BY rowid DESC LIMIT 50"

func (in *Inserter) workedSince(ctx context.Context, run db.Run, conversation string, since int64) (bool, error) {
	var fired []*string
	err := in.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, workedSinceSQL, run.BotID, conversation)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t *string
			if err := rows.Scan(db.StrictDests(&t)...); err != nil {
				return err
			}
			fired = append(fired, t)
		}
		return rows.Err()
	})
	if err != nil {
		return false, err
	}
	for _, t := range fired {
		if t == nil {
			continue
		}
		if at, ok := rstime.ParseRFC3339(*t); ok && at.Instant.UnixMilli() > since {
			return true, nil
		}
	}
	return false, nil
}

func (in *Inserter) quietSince(ctx context.Context, run db.Run, reportedAt int64) string {
	if run.NativeSessionID == nil {
		return "transcript_unreadable"
	}
	collected, err := in.d.Host.CollectHooks(ctx, ports.BotID(run.BotID))
	if err != nil {
		slog.Debug("agy hooks could not be collected before an insert", "run", run.ID, "error", err)
		return "hooks_unavailable"
	}
	if !collected {
		return "hooks_pending"
	}
	worked, err := in.workedSince(ctx, run, *run.NativeSessionID, reportedAt)
	if err != nil {
		return "hooks_unavailable"
	}
	if worked {
		return "newer_hook"
	}
	host, err := in.d.Host.BotHost(ctx, ports.BotID(run.BotID))
	if err != nil {
		return "host_unreachable"
	}
	last, ok := in.d.Host.LastWrite(ctx, run, host)
	if !ok {
		return "transcript_unreadable"
	}
	if last > reportedAt {
		return "transcript_grew"
	}
	return ""
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (in *Inserter) unchanged(ctx context.Context, run db.Run, turnID string) string {
	var now *db.Run
	if err := in.d.Store.Read(func(q db.CoreConn) (err error) {
		now, err = db.Fetch[db.Run](ctx, q, run.ID)
		return err
	}); err != nil || now == nil {
		return "run_unreadable"
	}
	if now.State != "running" || now.AgentStatus != "idle" || !eqPtr(now.PaneID, run.PaneID) || !eqPtr(now.NativeSessionID, run.NativeSessionID) {
		return "run_changed"
	}
	var turn *db.Turn
	if err := in.d.Store.Read(func(q db.CoreConn) (err error) {
		turn, err = db.InFlightTurn(ctx, q, run.ID)
		return err
	}); err != nil || turn == nil {
		return "turn_unreadable"
	}
	if turn.ID != turnID || turn.Delivery != "ok" {
		return "turn_changed"
	}
	return ""
}

func (in *Inserter) admit(ctx context.Context, run db.Run, current db.Turn) (Pane, string) {
	if current.Delivery != "ok" {
		return nil, "turn_not_delivered"
	}
	reported, waiting := in.d.Busy.WaitingReportedAt(ports.RunID(run.ID), ports.TurnID(current.ID))
	if !waiting {
		return nil, "statusline_not_waiting"
	}
	pane, ok := paneOf(run)
	if !ok {
		return nil, "no_pane"
	}
	client, err := in.d.Host.PaneFor(ctx, run)
	if err != nil {
		return nil, "host_unreachable"
	}
	read := func() (string, string) {
		s, err := client.ReadStyled(ctx, pane, deliv.ScanSource, deliv.DeliverScanLines)
		if err != nil {
			return "", "pane_unreadable"
		}
		return s, ""
	}
	before, why := read()
	if why != "" {
		return nil, why
	}
	if why, rest := in.atRest(before); !rest {
		return nil, why
	}
	if why := in.quietSince(ctx, run, reported); why != "" {
		return nil, why
	}
	_ = in.d.Clock.Sleep(ctx, screenSettle)
	screen, why := read()
	if why != "" {
		return nil, why
	}
	if why, rest := in.atRest(screen); !rest {
		return nil, why
	}
	if screen != before {
		return nil, "screen_moving"
	}
	in.race("agy_insert_after_screen", run.BotID)
	if why := in.unchanged(ctx, run, current.ID); why != "" {
		return nil, why
	}
	return client, ""
}

func paneOf(run db.Run) (string, bool) {
	if run.PaneID == nil {
		return "", false
	}
	p := strings.TrimSpace(*run.PaneID)
	return p, p != ""
}

func (in *Inserter) typedByTheUser(ctx context.Context, turnID string) (bool, error) {
	var ok bool
	err := in.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM messages WHERE turn_id = ? AND role = 'user' AND relay_from IS NOT NULL)\n"+
			"            AND NOT EXISTS(SELECT 1 FROM schedule_occurrences WHERE turn_id = ?)", turnID, turnID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return sql.ErrNoRows
		}
		return rows.Scan(db.StrictDests(&ok)...)
	})
	return ok, err
}

func TextHash(text string, replyJSON *string) string {
	in := []byte(text)
	if q := messages.ParseReplyQuote(replyJSON); q != nil {
		canon, err := serdejson.MarshalString(*q)
		if err != nil {
			canon = "null"
		}
		in = append(in, "\x1freply\x1f"...)
		in = append(in, canon...)
	}
	sum := sha256.Sum256(in)
	return hex.EncodeToString(sum[:])
}

func DeliveryOf(stored string) string {
	switch stored {
	case "ok", "unverified":
		return stored
	}
	return "unknown"
}

type steerRecord struct {
	turnID, hash, delivery string
	messageID              *string
	attachmentsBound       bool
}

func (in *Inserter) loadSteer(ctx context.Context, bot, requestID string) (*steerRecord, error) {
	var out *steerRecord
	err := in.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT turn_id, text_hash, delivery, message_id, attachments_bound FROM codex_steers WHERE bot_id = ? AND client_request_id = ?", bot, requestID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var r steerRecord
			if err := rows.Scan(db.StrictDests(&r.turnID, &r.hash, &r.delivery, &r.messageID, &r.attachmentsBound)...); err != nil {
				return err
			}
			out = &r
		}
		return rows.Err()
	})
	return out, err
}

func (in *Inserter) exec(ctx context.Context, query string, args ...any) error {
	return in.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, query, args...)
		return err
	})
}

func (in *Inserter) forgetPending(ctx context.Context, bot, requestID string) bool {
	if err := in.exec(context.WithoutCancel(ctx), "DELETE FROM codex_steers WHERE bot_id = ? AND client_request_id = ? AND delivery = 'pending'", bot, requestID); err != nil {
		slog.Warn("could not drop the pending codex steer record", "error", err)
		return false
	}
	return true
}

func (in *Inserter) firstUserMessage(ctx context.Context, q db.CoreConn, turnID, cols string, dest ...any) error {
	rows, err := q.QueryContext(ctx, "SELECT "+cols+" FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at, rowid LIMIT 1", turnID)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	return rows.Scan(db.StrictDests(dest...)...)
}

func (in *Inserter) Insert(ctx context.Context, bot db.Bot, run db.Run, current, queued db.Turn) error {
	byUser, err := in.typedByTheUser(ctx, queued.ID)
	if err != nil {
		return err
	}
	if !byUser {
		return nil
	}
	if err := in.d.Busy.Restore(ctx, run); err != nil {
		return err
	}
	var client Pane
	var why string
	if err := in.d.Host.PaneReadyForPrompt(ctx, bot, run, queued.ConversationID); err != nil {
		why = "pane_not_ready"
	} else {
		client, why = in.admit(ctx, run, current)
	}
	if why != "" {
		slog.Debug("agy 還不能插話：留在佇列", "bot", bot.ID, "turn", queued.ID, "why", why)
		in.noteHeld(ctx, run, &why)
		in.d.Host.ScheduleFlushRetry(ports.BotID(bot.ID), Recheck)
		return nil
	}
	if queued.ClientRequestID == nil {
		return nil
	}
	requestID := *queued.ClientRequestID
	var shown string
	var shownReply *string
	if err := in.d.Store.Read(func(q db.CoreConn) error {
		return in.firstUserMessage(ctx, q, queued.ID, "content, reply_quote_json", &shown, &shownReply)
	}); err != nil {
		return err
	}
	if err := in.exec(ctx, "INSERT INTO codex_steers (bot_id, client_request_id, turn_id, text_hash, delivery, message_id, created_at, attachments_bound) VALUES (?,?,?,?,'pending',NULL,?,0)",
		bot.ID, requestID, current.ID, TextHash(shown, shownReply), db.Now()); err != nil {
		return err
	}
	in.race("agy_insert_before_typing", bot.ID)
	text := ""
	if queued.PromptText != nil {
		text = *queued.PromptText
	}
	done := in.begin(ports.RunID(run.ID), ports.TurnID(current.ID))
	d, err := in.d.Host.DeliverQueued(ctx, client, run, bot, text)
	var outcome string
	switch {
	case err != nil && in.d.Host.NeverApplied(err):
		done()
		slog.Info("插話一個字都沒打進去：留在佇列，稍後再試", "bot", bot.ID, "turn", queued.ID, "reason", "pane_send_refused")
		if !in.forgetPending(ctx, bot.ID, requestID) {
			in.markNeverApplied(steerKey{bot: bot.ID, requestID: requestID})
		}
		in.d.Host.ScheduleFlushRetry(ports.BotID(bot.ID), Recheck)
		return nil
	case err != nil:
		slog.Warn("插話打字沒有回應，不知道送出了沒有", "bot", bot.ID, "turn", queued.ID, "error", err)
		outcome = "unknown"
	case d.Kind == deliv.Submitted:
		outcome = "ok"
	case d.Kind == deliv.Handed || d.Kind == deliv.Unverified:
		outcome = "unverified"
	case d.Kind == deliv.NotAttempted:
		done()
		slog.Info("插話一個字都沒打進去：留在佇列，稍後再試", "bot", bot.ID, "turn", queued.ID, "reason", d.Reason)
		reason := d.Reason
		in.noteHeld(ctx, run, &reason)
		if !in.forgetPending(ctx, bot.ID, requestID) {
			in.markNeverApplied(steerKey{bot: bot.ID, requestID: requestID})
		}
		in.d.Host.ScheduleFlushRetry(ports.BotID(bot.ID), Recheck)
		return nil
	default:
		slog.Warn("插話送出了，但證不出來", "bot", bot.ID, "turn", queued.ID, "why", d.Reason)
		outcome = "unknown"
	}
	done()
	in.d.Busy.NoteInserted(ports.RunID(run.ID))
	in.noteHeld(ctx, run, nil)
	if err := in.exec(context.WithoutCancel(ctx), "UPDATE codex_steers SET delivery = ? WHERE bot_id = ? AND client_request_id = ?", outcome, bot.ID, requestID); err != nil {
		slog.Warn("插話的送達結果沒寫進帳，補記時會當成 unknown", "bot", bot.ID, "error", err)
	}
	return in.absorb(ctx, bot.ID, requestID, queued, current.ID, outcome)
}

func (in *Inserter) Recover(ctx context.Context, bot ports.BotID, queued db.Turn) (bool, error) {
	if queued.ClientRequestID == nil {
		return false, nil
	}
	key := steerKey{bot: string(bot), requestID: *queued.ClientRequestID}
	row, err := in.loadSteer(ctx, key.bot, key.requestID)
	if err != nil {
		return false, err
	}
	if row == nil {
		in.clearNeverApplied(key)
		return false, nil
	}
	if row.delivery == "pending" && in.isNeverApplied(key) {
		if !in.forgetPending(ctx, key.bot, key.requestID) {
			in.d.Host.ScheduleFlushRetry(bot, Recheck)
			return true, nil
		}
		in.clearNeverApplied(key)
		return false, nil
	}
	in.clearNeverApplied(key)
	slog.Warn("這一則上次已經打進 agy，只補記成補充，不重送", "bot", bot, "turn", queued.ID, "into", row.turnID, "delivery", row.delivery)
	if err := in.absorb(ctx, key.bot, key.requestID, queued, row.turnID, DeliveryOf(row.delivery)); err != nil {
		return false, err
	}
	return true, nil
}

func (in *Inserter) absorb(ctx context.Context, bot, requestID string, queued db.Turn, into, outcome string) error {
	in.race("agy_insert_before_absorb", bot)
	now := db.Now()
	var message *db.Message
	var note *db.Message
	err := in.d.Store.Write(ctx, func(q db.CoreConn) error {
		var messageID string
		if err := in.firstUserMessage(ctx, q, queued.ID, "id", &messageID); err != nil {
			return err
		}
		for _, st := range []struct {
			query string
			args  []any
		}{
			{"UPDATE messages SET sent_via = 'supplement', created_at = ? WHERE id = ?", []any{now, messageID}},
			{"UPDATE messages SET turn_id = ? WHERE turn_id = ?", []any{into, queued.ID}},
			{"UPDATE ledger_items SET source_turn_id = ? WHERE source_turn_id = ?", []any{into, queued.ID}},
			{"DELETE FROM agy_image_marks WHERE turn_id = ?", []any{queued.ID}},
		} {
			if _, err := q.ExecContext(ctx, st.query, st.args...); err != nil {
				return err
			}
		}
		if outcome == "unknown" {
			m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: queued.ConversationID, TurnID: &into, Role: "system", Content: UnknownNote, Source: "system"})
			if err != nil {
				return err
			}
			note = &m
		}
		res, err := q.ExecContext(ctx, "DELETE FROM turns WHERE id = ? AND status = 'queued'", queued.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			if err != nil {
				return err
			}
			return fmt.Errorf("queued turn %s is no longer queued", queued.ID)
		}
		if _, err := q.ExecContext(ctx, "UPDATE codex_steers SET message_id = ?, attachments_bound = 1 WHERE bot_id = ? AND client_request_id = ?", messageID, bot, requestID); err != nil {
			return err
		}
		message, err = db.Fetch[db.Message](ctx, q, messageID)
		if err == nil && message == nil {
			err = sql.ErrNoRows
		}
		return err
	})
	if err != nil {
		return err
	}
	slog.Info("使用者的訊息插進等待背景工作的 agy 回合", "bot", bot, "turn", queued.ID, "into", into, "delivery", outcome)
	in.d.Host.MessageAdded(ctx, ports.BotID(bot), *message)
	if note != nil {
		in.d.Host.MessageAdded(ctx, ports.BotID(bot), *note)
	}
	in.d.Host.TurnChanged(ctx, ports.TurnID(into))
	in.d.Host.Emit(ctx, "resync", map[string]any{"reason": "agy_inserted", "turn_id": queued.ID})
	in.d.Host.ScheduleFlushRetry(ports.BotID(bot), Recheck)
	return nil
}

func (in *Inserter) AlreadyInserted(ctx context.Context, bot db.Bot, clientRequestID, text string, replyJSON *string) (*ports.PromptOut, error) {
	if bot.Kind != "agy" {
		return nil, nil
	}
	row, err := in.loadSteer(ctx, bot.ID, clientRequestID)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
	}
	if row == nil || row.messageID == nil {
		return nil, nil
	}
	if row.hash != TextHash(text, replyJSON) {
		return nil, ports.NewLcConflict("client_request_id already used with different text", map[string]any{"reason": "text_mismatch", "turn_id": row.turnID})
	}
	if !row.attachmentsBound {
		return nil, nil
	}
	steered := "steered"
	return &ports.PromptOut{TurnID: ports.TurnID(row.turnID), MessageID: *row.messageID, Delivery: DeliveryOf(row.delivery), SendNow: &steered}, nil
}
