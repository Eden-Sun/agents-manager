package prompt

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	queueRestampSecs = 5
	maxPromptResends = 1
	SendNowNote      = "被插隊送出打斷（claude send-now）"
	unretractedNote  = "沒有送出：一個字都沒打，但這一則撤不回來，改收成 failed。"
	herdrUpdateRes   = "herdr_update"

	markClaimSQL      = "UPDATE turns SET delivered_at=?, restamp_pending=1 WHERE id=? AND delivered_at IS NULL"
	markDeliverySQL   = "UPDATE turns SET delivery=?,\n                delivery_verified=CASE WHEN status='completed' AND native_turn_id IS NOT NULL THEN 1 ELSE ? END,\n                auto_resend=?,\n                resend_count = CASE WHEN ? = 0 THEN MAX(resend_count, ?) ELSE resend_count END\n          WHERE id=?"
	restampTargetSQL  = "SELECT t.created_at, t.delivered_at, b.kind FROM turns t LEFT JOIN conversations c ON c.id=t.conversation_id LEFT JOIN bots b ON b.id=c.bot_id WHERE t.id=? AND t.restamp_pending=1"
	restampClearSQL   = "UPDATE turns SET restamp_pending=0 WHERE id=? AND restamp_pending=1"
	restampMsgsSQL    = "WHERE turn_id=? AND role='user' AND sent_via IS NULL AND created_at<=?"
	restampBotSQL     = "SELECT c.bot_id FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE t.id=?"
	restampMoveSQL    = "UPDATE messages SET created_at=? WHERE id=? AND created_at<?"
	restampFinishSQL  = "UPDATE turns SET restamp_pending=0 WHERE id=? AND delivered_at=? AND restamp_pending=1"
	rearmScanSQL      = "SELECT t.id FROM turns t LEFT JOIN conversations c ON c.id=t.conversation_id LEFT JOIN bots b ON b.id=c.bot_id WHERE t.restamp_pending=1 AND (b.kind NOT IN "
	rearmScanTailSQL  = " OR b.id IS NULL) ORDER BY t.created_at, t.id"
	unbindAttachSQL   = "UPDATE attachments SET message_id = NULL, created_at = ?\n          WHERE message_id IN (SELECT id FROM messages WHERE id = ? OR turn_id = ?)"
	retractMsgsSQL    = "DELETE FROM messages WHERE id = ? OR turn_id = ?"
	retractTurnSQL    = "DELETE FROM turns WHERE id = ? AND status = 'in_flight'"
	retractClosedSQL  = "DELETE FROM turns WHERE id = ? AND status IN ('in_flight','failed')"
	answerMsgSQL      = "SELECT id FROM messages WHERE turn_id=? AND role='user' ORDER BY created_at, rowid LIMIT 1"
	answerBotSQL      = "SELECT bot_id FROM conversations WHERE id=?"
	queueTurnSQL      = "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, queue_class, created_at, prompt_text)\n         VALUES (?,?,NULL,'web','queued','pending',?,?,?,?)"
	queueMsgSQL       = "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, relay_unverified, relay_auth, reply_quote_json, created_at) VALUES (?,?,?,'user',?,'web',?,?,?,?,?)"
	sameTextSQL       = "SELECT content, reply_quote_json FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at LIMIT 1"
	restampRetryFloor = 20 * time.Millisecond

	sqliteConstraintUnique     = 2067
	sqliteConstraintPrimaryKey = 1555
)

var restampRetrySecs = [...]int{2, 5, 15, 30, 60}

type Emitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type TurnEvents interface {
	TurnChanged(ctx context.Context, turn ports.TurnID) error
}

type OwedDelivery interface {
	Closed(ctx context.Context, bot ports.BotID, turn ports.TurnID, delivery, note string) (bool, error)
	Delivered(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord) error
	SettleLocked(ctx context.Context, bot ports.BotID) error
	Uncommitted(run *string, turn, msg, delivery string, cause error) *ports.LcError
	UncommittedAnswer(t db.Turn, msgID string) *ports.LcError
}

type StoreDeps struct {
	Store  *db.CoreStore
	Clock  ports.Clock
	Tasks  ports.BgTasks
	Emit   Emitter
	Turns  TurnEvents
	Owed   OwedDelivery
	Images AgyImages
	Fast   bool

	KeepsQueued func(ctx context.Context, bot ports.BotID) (why string, keep bool)
}

type AgyImages interface {
	Begin(ctx context.Context, bot ports.BotID, turn ports.TurnID, conv string) error
}

type Prompts struct {
	d StoreDeps

	beforeClaim func(turn string)
}

func NewPrompts(d StoreDeps) (*Prompts, error) {
	if d.Store == nil || d.Clock == nil || d.Tasks == nil || d.Emit == nil || d.Turns == nil || d.Owed == nil || d.Images == nil || d.KeepsQueued == nil {
		return nil, ErrMissingDeps
	}
	return &Prompts{d: d}, nil
}

func fetchMessage(ctx context.Context, q db.CoreConn, id string) (*db.Message, error) {
	return db.Fetch[db.Message](ctx, q, id)
}

func (p *Prompts) EmitPromptMessage(ctx context.Context, botID, messageID string) error {
	var m *db.Message
	if err := p.d.Store.Read(func(q db.CoreConn) error {
		var err error
		m, err = fetchMessage(ctx, q, messageID)
		return err
	}); err != nil {
		return err
	}
	if m == nil {
		return nil
	}
	return p.d.Emit.Emit(ctx, "message_added", map[string]any{"bot_id": botID, "message": m})
}

func (p *Prompts) PublishPromptMessage(ctx context.Context, botID, messageID string) {
	if err := p.EmitPromptMessage(ctx, botID, messageID); err != nil {
		slog.Warn("could not read a prompt message for publication", "message", messageID, "error", err)
		_ = p.d.Emit.Emit(ctx, "resync", map[string]any{"reason": "prompt_message_unreadable"})
	}
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (p *Prompts) MarkDelivery(ctx context.Context, turnID string, rec stop.DeliveryRecord, at string) error {
	if turnID == "" {
		return errors.New("mark_delivery: empty turn id")
	}
	if p.beforeClaim != nil {
		p.beforeClaim(turnID)
	}
	first := false
	var waiters []string
	err := p.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, markClaimSQL, at, turnID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		first = n > 0
		auto := b2i(rec.AutoResend)
		if _, err = q.ExecContext(ctx, markDeliverySQL, rec.Stored, b2i(rec.Verified), auto, auto, maxPromptResends, turnID); err != nil {
			return err
		}
		waiters, err = turnctl.WaitersFollowTurn(ctx, q, turnID)
		return err
	})
	if err != nil {
		return err
	}
	for _, id := range waiters {
		if err := p.d.Turns.TurnChanged(ctx, ports.TurnID(id)); err != nil {
			slog.Warn("turn_changed after a waiting message joined the queue failed", "turn", id, "error", err)
		}
	}
	if first {
		if err := p.restamp(ctx, turnID); err != nil {
			slog.Warn("queued prompt restamp is durable and will be retried", "turn", turnID, "error", err)
			p.scheduleRestampRetry(turnID)
		}
	}
	return nil
}

func waitedSecs(queued, first string) int64 {
	q, ok1 := rstime.ParseRFC3339(queued)
	a, ok2 := rstime.ParseRFC3339(first)
	if !ok1 || !ok2 {
		return 0
	}
	return int64(a.Instant.Sub(q.Instant) / time.Second)
}

func messageIDs(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(db.StrictDests(&id)...); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func pendingUserMessages(ctx context.Context, q db.CoreConn, turnID, first string) ([]db.Message, error) {
	ids, err := messageIDs(ctx, q, "SELECT id FROM messages "+restampMsgsSQL+" ORDER BY rowid", turnID, first)
	if err != nil {
		return nil, err
	}
	out := make([]db.Message, 0, len(ids))
	for _, id := range ids {
		m, err := fetchMessage(ctx, q, id)
		if err != nil {
			return nil, err
		}
		if m != nil {
			out = append(out, *m)
		}
	}
	return out, nil
}

func (p *Prompts) restamp(ctx context.Context, turnID string) error {
	var (
		emit  []db.Message
		botID string
		first string
		done  bool
	)
	err := p.d.Store.Write(ctx, func(q db.CoreConn) error {
		var queued string
		var firstAt, kind sql.NullString
		err := queryRow(ctx, q, restampTargetSQL, []any{turnID}, &queued, &firstAt, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			done = true
			return nil
		}
		if err != nil {
			return err
		}
		if !kind.Valid {
			return errors.New("queued restamp bot unavailable")
		}
		if kinds.IsAPI(kind.String) {
			done = true
			return nil
		}
		if !firstAt.Valid {
			return fmt.Errorf("queued prompt restamp debt has no first delivered_at: %s", turnID)
		}
		first = firstAt.String
		if waitedSecs(queued, first) <= queueRestampSecs {
			done = true
			_, err := q.ExecContext(ctx, restampClearSQL, turnID)
			return err
		}
		pending, err := pendingUserMessages(ctx, q, turnID, first)
		if err != nil {
			return err
		}
		if len(pending) == 0 {
			done = true
			_, err := q.ExecContext(ctx, restampClearSQL, turnID)
			return err
		}
		if err := queryRow(ctx, q, restampBotSQL, []any{turnID}, &botID); err != nil {
			return err
		}
		for _, m := range pending {
			if m.CreatedAt < first {
				if _, err := q.ExecContext(ctx, restampMoveSQL, first, m.ID, first); err != nil {
					return err
				}
			}
		}
		emit, err = pendingUserMessages(ctx, q, turnID, first)
		return err
	})
	if err != nil || done {
		return err
	}
	for _, m := range emit {
		_ = p.d.Emit.Emit(ctx, "message_added", map[string]any{"bot_id": botID, "message": m})
	}
	return p.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, restampFinishSQL, turnID, first)
		return err
	})
}

func (p *Prompts) RearmQueuedPromptRestamps(ctx context.Context) error {
	var turns []string
	if err := p.d.Store.Read(func(q db.CoreConn) error {
		var err error
		turns, err = messageIDs(ctx, q, rearmScanSQL+kinds.APISQLList+rearmScanTailSQL)
		return err
	}); err != nil {
		return err
	}
	var failed error
	for _, t := range turns {
		if err := p.restamp(ctx, t); err != nil {
			slog.Warn("cannot finish queued prompt restamp yet", "turn", t, "error", err)
			if failed == nil {
				failed = err
			}
		}
	}
	return failed
}

func (p *Prompts) restampRetryDelay(attempt int) time.Duration {
	if p.d.Fast {
		return restampRetryFloor
	}
	return time.Duration(restampRetrySecs[min(attempt, len(restampRetrySecs)-1)]) * time.Second
}

func (p *Prompts) scheduleRestampRetry(turnID string) {
	p.d.Tasks.Go(context.Background(), "queued-prompt-restamp", func(ctx context.Context) {
		for attempt := 0; ; attempt++ {
			if err := p.d.Clock.Sleep(ctx, p.restampRetryDelay(attempt)); err != nil {
				return
			}
			err := p.restamp(ctx, turnID)
			if err == nil {
				return
			}
			slog.Warn("queued prompt restamp retry failed", "turn", turnID, "error", err)
		}
	})
}

func NotAttemptedError(runID string, reason string, retry bool) *ports.LcError {
	if retry {
		return ports.NewLcConflict(reason, map[string]any{"run_id": runID, "reason": reason, "retryable": retry, "sent": false})
	}
	return &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{"error": "delivery_unprovable", "reason": reason, "run_id": runID, "sent": false}}
}

type Retraction int

const (
	Withdrawn Retraction = iota + 1
	AlreadySettled
)

type Unretracted struct {
	Cause error
	Owed  error
}

func (u *Unretracted) Error() string { return u.Cause.Error() }

func (p *Prompts) Answer(u *Unretracted, runID, turnID, msgID, what string) *ports.LcError {
	if u.Owed != nil {
		r := runID
		return p.d.Owed.Uncommitted(&r, turnID, msgID, "failed", u.Owed)
	}
	return lcUpstream(what + ": " + u.Cause.Error())
}

func (p *Prompts) RetractUnsentTurn(ctx context.Context, botID, turnID, msgID string) (Retraction, *Unretracted) {
	return p.retractUnsent(ctx, botID, turnID, msgID, nil)
}

func (p *Prompts) retractUnsent(ctx context.Context, botID, turnID, msgID string, original *replaced) (Retraction, *Unretracted) {
	out := Withdrawn
	err := p.d.Store.Write(ctx, func(q db.CoreConn) error {
		stmt := retractTurnSQL
		if original != nil {
			if err := original.endTx(ctx, q, msgID); err != nil {
				return err
			}
			ended, err := queue.RunEnded(ctx, q, original.run)
			if err != nil {
				return err
			}
			if ended {
				stmt = retractClosedSQL
			}
		}
		if _, err := q.ExecContext(ctx, unbindAttachSQL, db.Now(), msgID, turnID); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, retractMsgsSQL, msgID, turnID); err != nil {
			return err
		}
		res, err := q.ExecContext(ctx, stmt, turnID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			out = AlreadySettled
			return errAlreadySettled
		}
		return nil
	})
	var un *Unretracted
	switch {
	case errors.Is(err, errAlreadySettled):
		slog.Warn("an unsent turn had already been closed by another path; left as it is", "turn", turnID)
	case err != nil:
		slog.Error("could not retract an unsent turn; failing it instead", "turn", turnID, "error", err)
		_, owed := p.d.Owed.Closed(ctx, ports.BotID(botID), ports.TurnID(turnID), "failed", unretractedNote)
		un = &Unretracted{Cause: err, Owed: owed}
		out = 0
	default:
		slog.Info("retracted a prompt that was never typed into the pane", "turn", turnID)
	}
	if err := p.d.Turns.TurnChanged(ctx, ports.TurnID(turnID)); err != nil {
		slog.Warn("turn_changed after a retraction failed", "turn", turnID, "error", err)
	}
	if un == nil && out == Withdrawn && original != nil {
		p.announceReplaced(ctx, original)
	} else if un == nil && out == Withdrawn {
		_ = p.d.Emit.Emit(ctx, "resync", map[string]any{"reason": "turn_retracted", "turn_id": turnID})
	}
	return out, un
}

var errAlreadySettled = errors.New("already settled")

func (p *Prompts) AnswerForTurn(ctx context.Context, t db.Turn) (ports.PromptOut, error) {
	var messageID string
	err := p.d.Store.Read(func(q db.CoreConn) error {
		err := queryRow(ctx, q, answerMsgSQL, []any{t.ID}, &messageID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if e := p.d.Owed.UncommittedAnswer(t, messageID); e != nil {
		return ports.PromptOut{}, e
	}
	if messageID != "" {
		var botID string
		err := p.d.Store.Read(func(q db.CoreConn) error {
			return queryRow(ctx, q, answerBotSQL, []any{t.ConversationID}, &botID)
		})
		if errors.Is(err, sql.ErrNoRows) {
			return ports.PromptOut{}, lcUpstream("the prompt conversation is gone")
		}
		if err != nil {
			return ports.PromptOut{}, lcUp(err)
		}
		if err := p.EmitPromptMessage(ctx, botID, messageID); err != nil {
			return ports.PromptOut{}, lcUp(err)
		}
	}
	delivery := t.Delivery
	switch {
	case t.Status == "queued":
		delivery = "queued"
	case t.Delivery == "ok" && t.DeliveryVerified == 0:
		delivery = "unverified"
	}
	return ports.PromptOut{TurnID: t.ID, MessageID: messageID, Delivery: delivery}, nil
}

func (p *Prompts) AnswerForTurnID(ctx context.Context, turnID string) (ports.PromptOut, error) {
	var t *db.Turn
	if err := p.d.Store.Read(func(q db.CoreConn) error {
		var err error
		t, err = db.Fetch[db.Turn](ctx, q, turnID)
		return err
	}); err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if t == nil {
		return ports.PromptOut{}, lcUpstream("the prompt was not sent and its turn is gone")
	}
	return p.AnswerForTurn(ctx, *t)
}

type Admission int

const (
	AdmissionGated Admission = iota
	AdmissionControlPlane
)

func heldRefusal(w ports.WindowHeld, now string) *ports.LcError {
	retry := int64(0)
	if n, ok := rstime.ParseRFC3339(now); ok {
		if e, ok := rstime.ParseRFC3339(w.ExpiresAt); ok {
			retry = max(int64(e.Instant.Sub(n.Instant)/time.Second), 0)
		}
	}
	if w.Resource == herdrUpdateRes {
		return &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{
			"reason": "herdr_updating", "resource": w.Resource, "retry_after_secs": retry, "retryable": true, "sent": false,
			"message": "herdr 正在更新並重啟 server，這幾秒不送新的 prompt（送進去的回合會被一起砍掉）；原樣重送即可。",
		}}
	}
	return &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{
		"reason": "maintenance_window", "resource": w.Resource, "held_by": w.Owner, "fence": w.Fence, "expires_at": w.ExpiresAt,
		"retry_after_secs": retry, "retryable": true, "sent": false,
		"message": fmt.Sprintf("%s 正在進行維護（%s 窗口），到 %s 為止不送新的 prompt；窗口關閉或過期就自動恢復。", w.Owner, w.Resource, w.ExpiresAt),
	}}
}

func unreadableRefusal(u ports.WindowUnreadable) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
		"reason": "maintenance_state_unavailable", "resource": u.Resource, "retry_after_secs": ports.UnreadableRetrySecs, "retryable": true, "sent": false,
		"message": fmt.Sprintf("讀不到 %s 維護窗口的狀態，所以不送新的 prompt（不確定有沒有窗口）；稍後原樣重送即可。", u.Resource),
	}}
}

func MaintenanceRefusal(ctx context.Context, m ports.MaintenancePort, admission Admission) *ports.LcError {
	if admission == AdmissionControlPlane {
		return nil
	}
	if m == nil {
		return unreadableRefusal(ports.WindowUnreadable{Resource: "restart", Error: "maintenance port missing"})
	}
	held, unreadable, err := m.WindowHeld(ctx)
	switch {
	case err != nil:
		return unreadableRefusal(ports.WindowUnreadable{Resource: "restart", Error: err.Error()})
	case unreadable != nil:
		return unreadableRefusal(*unreadable)
	case held != nil:
		return heldRefusal(*held, db.Now())
	}
	return nil
}

func QueueInsertError(botID, conv string, err error) *ports.LcError {
	if full := userQueueFull(err); full != nil {
		return full
	}
	if c := db.SQLiteExtendedCode(err); c == sqliteConstraintUnique || c == sqliteConstraintPrimaryKey {
		slog.Info("另一筆 prompt 已經在排隊，這次回 409", "bot", botID, "error", err)
		return ports.NewLcConflict("a turn is already queued for this bot", map[string]any{"conversation_id": conv})
	}
	slog.Error("排隊的 turn 寫不進去", "bot", botID, "error", err)
	return lcUp(err)
}

func (p *Prompts) QueueForNextTurn(ctx context.Context, conv, botID, text, deliver, clientRequestID string, relay RelaySrc) (ports.PromptOut, error) {
	if conv == "" || botID == "" {
		return ports.PromptOut{}, lcNotFound("conversation")
	}
	turnID, msgID := db.NewULID(), db.NewULID()
	var queueErr error
	err := p.d.Store.Write(ctx, func(q db.CoreConn) error {
		if err := turnctl.AdmitQueued(ctx, q, conv, relay.QueueClass); err != nil {
			queueErr = err
			return err
		}
		if _, err := q.ExecContext(ctx, queueTurnSQL, turnID, conv, clientRequestID, string(relay.QueueClass), db.Now(), deliver); err != nil {
			queueErr = err
			return err
		}
		_, err := q.ExecContext(ctx, queueMsgSQL, msgID, conv, turnID, text, relay.From, relay.Unverified, relay.Auth, relay.ReplyJSON, db.Now())
		return err
	})
	if queueErr != nil {
		return ports.PromptOut{}, QueueInsertError(botID, conv, queueErr)
	}
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if err := p.d.Images.Begin(ctx, ports.BotID(botID), ports.TurnID(turnID), conv); err != nil {
		slog.Warn("agy images: turn snapshot not taken", "turn", turnID, "error", err)
	}
	p.PublishPromptMessage(ctx, botID, msgID)
	if err := p.d.Turns.TurnChanged(ctx, ports.TurnID(turnID)); err != nil {
		slog.Warn("turn_changed after queueing failed", "turn", turnID, "error", err)
	}
	slog.Info("對方回合中：prompt 排進佇列，等回合結束再送", "bot", botID, "turn", turnID)
	return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: "queued"}, nil
}

func (p *Prompts) CheckSameText(ctx context.Context, turn db.Turn, text string, replyJSON *string) error {
	var prev string
	var prevReply sql.NullString
	found := true
	err := p.d.Store.Read(func(q db.CoreConn) error {
		err := queryRow(ctx, q, sameTextSQL, []any{turn.ID}, &prev, &prevReply)
		if errors.Is(err, sql.ErrNoRows) {
			found = false
			return nil
		}
		return err
	})
	if err != nil {
		return lcUp(err)
	}
	if !found {
		return nil
	}
	var pr *string
	if prevReply.Valid {
		pr = &prevReply.String
	}
	if prev != text || !eqPtr(pr, replyJSON) {
		return ports.NewLcConflict("client_request_id already used with different text", map[string]any{"reason": "text_mismatch", "turn_id": turn.ID})
	}
	return nil
}
