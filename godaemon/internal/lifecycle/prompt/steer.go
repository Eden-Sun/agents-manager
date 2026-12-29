package prompt

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	steerMemoCap       = 1024
	keepSteersSecs     = 7 * 24 * 3600
	pruneSteersSQL     = "DELETE FROM codex_steers WHERE created_at < ?"
	loadSteerSQL       = "SELECT turn_id, text_hash, delivery, message_id, attachments_bound, pending_attachments_json FROM codex_steers WHERE bot_id = ? AND client_request_id = ?"
	openSteerSQL       = "INSERT INTO codex_steers (bot_id, client_request_id, turn_id, text_hash, delivery, message_id, created_at, attachments_bound, pending_attachments_json) VALUES (?,?,?,?,'pending',NULL,?,0,?)"
	recordSteerSQL     = "UPDATE codex_steers SET delivery = ? WHERE bot_id = ? AND client_request_id = ?"
	forgetSteerSQL     = "DELETE FROM codex_steers WHERE bot_id = ? AND client_request_id = ? AND delivery = 'pending'"
	steerMessageSQL    = "UPDATE codex_steers SET message_id = ? WHERE bot_id = ? AND client_request_id = ?"
	steerBoundSQL      = "UPDATE codex_steers SET attachments_bound = 1, pending_attachments_json = NULL WHERE bot_id = ? AND client_request_id = ?"
	steerReusedMsg     = "client_request_id was already used for a different prompt"
	steerUnsavedMsg    = "字已經送進 codex 了，但這一句還沒記成訊息；用同一個 client_request_id 重送只會補記、不會再打一次。"
	steerUnboundMsg    = "字已經送進 pane 了，但附件還沒綁到這一則；用同一個 client_request_id 重送只會補綁、不會再打一次。"
	steeredLabel       = "steered"
	sendNowUncommitted = "send_now_state_uncommitted"
)

type ClaudeSteerDelivery interface {
	SteerDelivery(ctx context.Context, guard ports.BotLockGuard, c queue.RunClient, run db.Run, bot db.Bot, text string, plan queue.Plan) (queue.Delivered, error)
}

type SupplementWriter interface {
	InsertSupplement(ctx context.Context, botID string, turn db.Turn, text string, relay RelaySrc) (db.Message, error)
}

type SteerDeps struct {
	Store       *db.CoreStore
	Delivery    DeliveryExec
	ClaudeSteer ClaudeSteerDelivery
	Draft       ComposerDraft
	Supplements SupplementWriter
	Attach      Attachments
	Prompts     *Prompts
}

type steered struct {
	text             string
	turnID           string
	delivery         string
	messageID        *string
	published        bool
	bindPending      bool
	pendingFiles     []Attachment
	attachmentsBound bool
	storedFiles      []Attachment
	hasStored        bool
}

type steerKey struct{ bot, crid string }

type Steerer struct {
	d SteerDeps

	mu   sync.Mutex
	memo map[steerKey]steered
}

func NewSteerer(d SteerDeps) (*Steerer, error) {
	if d.Store == nil || d.Delivery == nil || d.ClaudeSteer == nil || d.Draft == nil || d.Supplements == nil || d.Attach == nil || d.Prompts == nil {
		return nil, ErrMissingDeps
	}
	return &Steerer{d: d, memo: map[steerKey]steered{}}, nil
}

func SteerTextHash(text string, replyJSON *string) string {
	in := []byte(text)
	if replyJSON != nil {
		in = append(in, "\x1freply\x1f"...)
		in = append(in, *replyJSON...)
	}
	sum := sha256.Sum256(in)
	return hex.EncodeToString(sum[:])
}

func steerDeliveryOf(stored string) string {
	switch stored {
	case "ok", "unverified":
		return stored
	}
	return "unknown"
}

func (s *Steerer) remember(k steerKey, st steered) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.memo[k]; !ok && len(s.memo) >= steerMemoCap {
		for victim := range s.memo {
			delete(s.memo, victim)
			break
		}
	}
	s.memo[k] = st
}

func (s *Steerer) recalled(k steerKey) (steered, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.memo[k]
	return st, ok
}

func (s *Steerer) forgetMemo(k steerKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.memo, k)
}

func (s *Steerer) load(ctx context.Context, k steerKey) (*steered, string, error) {
	var turnID, hash, stored string
	var msg sql.NullString
	var bound bool
	var pending sql.NullString
	found := false
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, loadSteerSQL, k.bot, k.crid)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		found = true
		return rows.Scan(db.StrictDests(&turnID, &hash, &stored, &msg, &bound, &pending)...)
	})
	if err != nil || !found {
		return nil, "", err
	}
	st := &steered{turnID: turnID, delivery: steerDeliveryOf(stored), attachmentsBound: bound}
	if msg.Valid {
		v := msg.String
		st.messageID = &v
	}
	if pending.Valid {
		if err := json.Unmarshal([]byte(pending.String), &st.storedFiles); err != nil {
			return nil, "", fmt.Errorf("codex steer 的附件紀錄壞掉：%w", err)
		}
		st.hasStored = true
	}
	return st, hash, nil
}

func (s *Steerer) write(ctx context.Context, stmt string, args ...any) error {
	return s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	})
}

func (s *Steerer) open(ctx context.Context, k steerKey, turnID, hash, replaces string, files []Attachment) error {
	if files == nil {
		files = []Attachment{}
	}
	pending, err := json.Marshal(files)
	if err != nil {
		return lcUp(err)
	}
	var refusal error
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		if replaces != "" {
			if refusal = holdReplaced(ctx, q, replaces); refusal != nil {
				return refusal
			}
		}
		_, err := q.ExecContext(ctx, openSteerSQL, k.bot, k.crid, turnID, hash, db.Now(), string(pending))
		return err
	})
	if refusal != nil {
		return refusal
	}
	if err != nil {
		return lcUp(err)
	}
	return nil
}

func (s *Steerer) forgetPending(ctx context.Context, k steerKey, original *replaced) {
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		if original != nil {
			if err := original.endTx(ctx, q, ""); err != nil {
				return err
			}
		}
		_, err := q.ExecContext(ctx, forgetSteerSQL, k.bot, k.crid)
		return err
	}); err != nil {
		slog.Warn("could not drop the pending codex steer record", "error", err)
		return
	}
	if original != nil {
		s.d.Prompts.announceReplaced(ctx, original)
	}
}

func (s *Steerer) prior(ctx context.Context, bot db.Bot, k steerKey, text string, relay RelaySrc) (*steered, error) {
	st, ok := s.recalled(k)
	if !ok {
		loaded, hash, err := s.load(ctx, k)
		if err != nil {
			return nil, lcUp(err)
		}
		if loaded == nil {
			return nil, nil
		}
		if hash != SteerTextHash(text, relay.ReplyJSON) {
			return nil, lcConflict(steerReusedMsg, map[string]any{"turn_id": loaded.turnID})
		}
		loaded.text = text
		if bot.Kind == "agy" && loaded.hasStored && !loaded.attachmentsBound {
			loaded.pendingFiles = loaded.storedFiles
			loaded.bindPending = true
			loaded.published = loaded.messageID != nil
		}
		st = *loaded
	}
	if st.text != text {
		return nil, lcConflict(steerReusedMsg, map[string]any{"turn_id": st.turnID})
	}
	return &st, nil
}

func (s *Steerer) Replay(ctx context.Context, bot db.Bot, text, crid string, files []Attachment, relay RelaySrc) (*ports.PromptOut, error) {
	k := steerKey{bot.ID, crid}
	st, err := s.prior(ctx, bot, k, text, relay)
	if err != nil || st == nil {
		return nil, err
	}
	return doneOut(s.finish(ctx, bot, k, *st, files, relay))
}

func (s *Steerer) Steer(ctx context.Context, guard ports.BotLockGuard, c Client, run db.Run, bot db.Bot, turn db.Turn, text, deliver, crid string, mode queue.Mode, files []Attachment, relay RelaySrc, replaces string) (ports.PromptOut, error) {
	k := steerKey{bot.ID, crid}
	if err := s.write(ctx, pruneSteersSQL, db.IsoIn(-keepSteersSecs)); err != nil {
		slog.Debug("codex_steers prune failed", "error", err)
	}
	prior, err := s.prior(ctx, bot, k, text, relay)
	if err != nil {
		return ports.PromptOut{}, err
	}
	if prior != nil {
		return s.finish(ctx, bot, k, *prior, files, relay)
	}
	plan, not, err := s.d.Delivery.PlanDelivery(ctx, c, run, bot, deliver, true)
	if err != nil {
		return ports.PromptOut{}, lcUp(err)
	}
	if not != nil {
		return ports.PromptOut{}, s.d.Draft.WithDraft(ctx, c, run, bot, NotAttemptedError(run.ID, not.Reason, not.Retry))
	}
	if err := s.open(ctx, k, turn.ID, SteerTextHash(text, relay.ReplyJSON), replaces, files); err != nil {
		return ports.PromptOut{}, err
	}
	var res delivery.Delivered
	if mode == queue.ClaudeSteer {
		res, err = s.d.ClaudeSteer.SteerDelivery(ctx, guard, c, run, bot, deliver, plan)
	} else {
		res, err = s.d.Delivery.ExecuteDelivery(ctx, c, run, bot, deliver, plan)
	}
	effect := delivery.EffectOf(res, err)
	if errors.Is(err, queue.ErrBotLockNotHeld) {
		effect = delivery.NothingTyped
	}
	if effect != delivery.MaybeSent {
		s.forgetPending(ctx, k, s.d.Prompts.replacing(ctx, bot.ID, replaces, run.ID, effect))
	}
	outcome := "unknown"
	switch {
	case effect == delivery.TypedNotSent && replaces != "":
		return s.d.Prompts.AnswerForTurnID(ctx, replaces)
	case err != nil && effect != delivery.MaybeSent:
		return ports.PromptOut{}, NotAttemptedError(run.ID, "pane_send_refused", true)
	case err != nil:
		slog.Warn("codex steer 打字沒有回應，不知道送出了沒有", "bot", bot.Name, "error", err)
	case res.Kind == delivery.Submitted:
		outcome = "ok"
	case res.Kind == delivery.Handed || res.Kind == delivery.Unverified:
		outcome = "unverified"
	case res.Kind == delivery.NotAttempted:
		return ports.PromptOut{}, s.d.Draft.WithDraft(ctx, c, run, bot, NotAttemptedError(run.ID, res.Reason, res.Retry))
	default:
		slog.Warn("codex steer 送出了，但證不出來", "bot", bot.Name, "reason", res.Reason)
	}
	if err := s.write(ctx, recordSteerSQL, outcome, k.bot, k.crid); err != nil {
		slog.Warn("codex steer 送達結果沒寫進帳，重送時會當成 unknown", "bot", bot.Name, "error", err)
	}
	st := steered{text: text, turnID: turn.ID, delivery: outcome}
	s.remember(k, st)
	return s.finish(ctx, bot, k, st, files, relay)
}

func steerUncommitted(turnID string, err error, msg string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUncommitted, Body: map[string]any{
		"error": sendNowUncommitted, "turn_id": turnID, "sent": true, "retryable": true, "detail": fmt.Sprint(err), "message": msg,
	}}
}

func (s *Steerer) bindCommit(ctx context.Context, k steerKey, msgID string, files []Attachment) error {
	return s.d.Store.Write(ctx, func(q db.CoreConn) error {
		if err := s.d.Attach.BindTx(ctx, q, msgID, files); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, steerBoundSQL, k.bot, k.crid)
		return err
	})
}

func (s *Steerer) finish(ctx context.Context, bot db.Bot, k steerKey, st steered, files []Attachment, relay RelaySrc) (ports.PromptOut, error) {
	if st.messageID == nil {
		var turn *db.Turn
		err := s.d.Store.Read(func(q db.CoreConn) (err error) {
			turn, err = db.Fetch[db.Turn](ctx, q, st.turnID)
			return err
		})
		if err == nil && turn == nil {
			err = fmt.Errorf("the steered turn is gone")
		}
		var m db.Message
		if err == nil {
			m, err = s.d.Supplements.InsertSupplement(ctx, bot.ID, *turn, st.text, relay)
		}
		if err != nil {
			return ports.PromptOut{}, steerUncommitted(st.turnID, err, steerUnsavedMsg)
		}
		id := m.ID
		st.messageID = &id
		if err := s.write(ctx, steerMessageSQL, id, k.bot, k.crid); err != nil {
			slog.Warn("codex steer 的訊息沒記進帳，重送可能多補記一則", "error", err)
		}
		s.remember(k, st)
	}
	if st.published && !st.bindPending {
		label := steeredLabel
		return ports.PromptOut{TurnID: st.turnID, MessageID: *st.messageID, Delivery: st.delivery, SendNow: &label}, nil
	}
	bindFiles := files
	if st.bindPending {
		bindFiles = st.pendingFiles
	}
	if err := s.bindCommit(ctx, k, *st.messageID, bindFiles); err != nil {
		st.bindPending = len(bindFiles) > 0
		st.pendingFiles = bindFiles
		if !st.published {
			s.d.Prompts.PublishPromptMessage(ctx, bot.ID, *st.messageID)
			st.published = true
		}
		s.remember(k, st)
		return ports.PromptOut{}, steerUncommitted(st.turnID, err, steerUnboundMsg)
	}
	if st.bindPending || !st.published {
		s.d.Prompts.PublishPromptMessage(ctx, bot.ID, *st.messageID)
		st.published = true
		st.bindPending = false
		st.pendingFiles = nil
		s.remember(k, st)
	}
	label := steeredLabel
	return ports.PromptOut{TurnID: st.turnID, MessageID: *st.messageID, Delivery: st.delivery, SendNow: &label}, nil
}
