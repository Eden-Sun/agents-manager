package stop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	InterruptNote        = "interrupted by user"
	SendNowNote          = "被插隊送出打斷（claude send-now）"
	restartInterruptNote = "interrupted by user（在 daemon 重啟之前；重啟時照 session log 補收）"
	escLogSlack          = time.Second
)

var retryDelays = []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second}

type KeyFate int

const (
	KeyApplied KeyFate = iota
	KeyNotApplied
	KeyUnknown
)

func keyFate(err error) KeyFate {
	switch {
	case err == nil:
		return KeyApplied
	case herdr.NeverApplied(err):
		return KeyNotApplied
	}
	return KeyUnknown
}

type Evidence int

const (
	EvidenceNothing Evidence = iota
	EvidenceEcho
)

type stage int

const (
	owedStage stage = iota
	unconfirmedStage
)

type newTurn struct {
	id       ports.TurnID
	delivery *DeliveryRecord
	at       string
}

type pending struct {
	runID  ports.RunID
	turnID ports.TurnID
	note   string
	stage  stage
	next   *newTurn
	proof  SentProof
	escAt  *time.Time
}

func (s *Service) pending(bot ports.BotID) []pending {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.ledger[bot])
	for i := range out {
		if out[i].next != nil {
			n := *out[i].next
			out[i].next = &n
		}
	}
	return out
}

func (s *Service) record(bot ports.BotID, p pending) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := slices.DeleteFunc(s.ledger[bot], func(x pending) bool { return x.turnID == p.turnID })
	s.ledger[bot] = append(list, p)
}

func (s *Service) forget(bot ports.BotID, turn ports.TurnID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := slices.DeleteFunc(s.ledger[bot], func(x pending) bool { return x.turnID == turn })
	if len(list) == 0 {
		delete(s.ledger, bot)
		return
	}
	s.ledger[bot] = list
}

func (s *Service) Owes(bot ports.BotID, turn ports.TurnID) bool { return s.owedTurn(bot) == turn }

func (s *Service) owedTurn(bot ports.BotID) ports.TurnID {
	list := s.pending(bot)
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].stage == owedStage {
			return list[i].turnID
		}
	}
	return ""
}

func (s *Service) Interrupted(ctx context.Context, bot ports.BotID, run ports.RunID, turn ports.TurnID, note string) error {
	return s.owe(ctx, bot, pending{runID: run, turnID: turn, note: note})
}

func (s *Service) SendNowInterrupted(ctx context.Context, bot ports.BotID, run ports.RunID, turn, next ports.TurnID) error {
	return s.owe(ctx, bot, pending{runID: run, turnID: turn, note: SendNowNote, next: &newTurn{id: next}})
}

func (s *Service) OweDelivery(bot ports.BotID, next ports.TurnID, delivery *DeliveryRecord, at string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.ledger[bot] {
		if p.next != nil && p.next.id == next {
			p.next.delivery, p.next.at = delivery, at
			return
		}
	}
}

func (s *Service) owe(ctx context.Context, bot ports.BotID, p pending) error {
	ctx = context.WithoutCancel(ctx)
	if p.next == nil {
		for _, x := range s.pending(bot) {
			if x.turnID == p.turnID {
				p.next = x.next
				break
			}
		}
	}
	if err := s.close(ctx, bot, p); err != nil {
		slog.Warn("鍵已經生效，回合卻沒收成：記成欠著，之後補", "bot", bot, "turn", p.turnID, "error", err)
		s.record(bot, p)
		s.scheduleRetry(bot)
		return err
	}
	s.forget(bot, p.turnID)
	return nil
}

func (s *Service) unconfirmed(ctx context.Context, bot ports.BotID, run ports.RunID, turn ports.TurnID, note string, escAt time.Time) (bool, error) {
	p := pending{runID: run, turnID: turn, note: note, stage: unconfirmedStage, escAt: &escAt}
	if s.escLanded(ctx, bot, p) {
		slog.Info("herdr 沒回 Esc，但 log 裡已經有這次的中斷紀錄：照打斷收", "bot", bot, "turn", turn)
		p.stage = owedStage
		if err := s.owe(ctx, bot, p); err != nil {
			return false, err
		}
		return true, nil
	}
	slog.Warn("不知道打斷的鍵有沒有進 pane：回合留在 in_flight，等證據", "bot", bot, "turn", turn)
	s.record(bot, p)
	s.scheduleRetry(bot)
	return false, nil
}

func (s *Service) escLanded(ctx context.Context, botID ports.BotID, p pending) bool {
	if p.escAt == nil {
		return false
	}
	bot, err := fetch[db.Bot](ctx, s, botID)
	if err != nil || bot == nil {
		return false
	}
	run, err := fetch[db.Run](ctx, s, p.runID)
	if err != nil || run == nil {
		return false
	}
	since := p.escAt.Add(-escLogSlack)
	var created string
	if found, err := s.queryRow(ctx, "SELECT created_at FROM turns WHERE id=?", []any{p.turnID}, &created); err == nil && found {
		if began, ok := rstime.ParseRFC3339(created); ok && began.Instant.After(since) {
			since = began.Instant
		}
	}
	return s.logInterruptedSince(ctx, *bot, *run, since)
}

func (s *Service) UnconfirmedSendNow(bot ports.BotID, run ports.RunID, turn ports.TurnID, proof SentProof) {
	slog.Warn("不知道插隊送出的鍵有沒有生效：被插隊的那一筆留在 in_flight，等證據", "bot", bot, "turn", turn)
	s.record(bot, pending{runID: run, turnID: turn, note: SendNowNote, stage: unconfirmedStage, proof: proof})
}

func (s *Service) SettleLocked(ctx context.Context, bot ports.BotID, evidence Evidence) error {
	ctx = context.WithoutCancel(ctx)
	var failed error
	for _, p := range s.pending(bot) {
		if err := s.settleOne(ctx, bot, p, evidence); err != nil {
			slog.Warn("欠著的收尾還是寫不進去", "bot", bot, "turn", p.turnID, "error", err)
			if failed == nil {
				failed = err
			}
		}
	}
	return failed
}

func (s *Service) settleOne(ctx context.Context, bot ports.BotID, p pending, evidence Evidence) error {
	var status string
	var run *string
	found, err := s.queryRow(ctx, "SELECT status, run_id FROM turns WHERE id=?", []any{p.turnID}, &status, &run)
	if err != nil {
		return err
	}
	oldInFlight := found && status == "in_flight" && run != nil && *run == p.runID
	newUnbound := false
	if p.next != nil {
		var n int64
		if _, err := s.queryRow(ctx, "SELECT COUNT(*) FROM turns WHERE id=? AND status='in_flight' AND run_id IS NULL", []any{p.next.id}, &n); err != nil {
			return err
		}
		newUnbound = n > 0
	}
	if !oldInFlight && !newUnbound {
		slog.Info("打斷的帳作廢：那一筆已經不在飛了", "bot", bot, "turn", p.turnID)
		s.forget(bot, p.turnID)
		return nil
	}
	proven := p.stage == owedStage || evidence == EvidenceEcho ||
		(p.proof != nil && p.proof.Shows(ctx)) || s.escLanded(ctx, bot, p)
	if !proven {
		return nil
	}
	if err := s.close(ctx, bot, p); err != nil {
		return err
	}
	slog.Info("補上了打斷的收尾", "bot", bot, "turn", p.turnID)
	s.forget(bot, p.turnID)
	return nil
}

func (s *Service) settleRetry(ctx context.Context, bot ports.BotID) error {
	guard, err := s.d.Locks.LockBot(ctx, bot)
	if err != nil {
		return err
	}
	defer guard.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.SettleLocked(ctx, bot, EvidenceNothing)
}

func (s *Service) CloseTurn(ctx context.Context, bot ports.BotID, run ports.RunID, turn ports.TurnID, note string) error {
	return s.close(context.WithoutCancel(ctx), bot, pending{runID: run, turnID: turn, note: note})
}

const inFlightOfRunSQL = "SELECT t.id, c.bot_id FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE t.run_id=? AND t.status='in_flight'"

func (s *Service) inFlightOfRun(ctx context.Context, run ports.RunID) (turn, bot string, found bool, err error) {
	found, err = s.queryRow(ctx, inFlightOfRunSQL, []any{run}, &turn, &bot)
	return turn, bot, found, err
}

func (s *Service) FailInFlight(ctx context.Context, run ports.RunID, note string) error {
	turn, bot, found, err := s.inFlightOfRun(ctx, run)
	if err != nil || !found {
		return err
	}
	return s.CloseTurn(ctx, bot, run, turn, note)
}

func (s *Service) FailInFlightOrOwe(ctx context.Context, run ports.RunID, note string) error {
	turn, bot, found, err := s.inFlightOfRun(ctx, run)
	if err != nil || !found {
		return err
	}
	return s.Interrupted(ctx, bot, run, turn, note)
}

const unboundSendNowFailed = "插隊送出的鍵生效了，但這個 run 已經不在（或另有回合在飛），這一則接不上去。"

func conversationOf(ctx context.Context, q db.CoreConn, turn ports.TurnID) (string, error) {
	t, err := db.Fetch[db.Turn](ctx, q, turn)
	if err != nil {
		return "", err
	}
	if t == nil {
		return "", fmt.Errorf("turn %s not found", turn)
	}
	return t.ConversationID, nil
}

type partialReply struct{ reply, snapshot string }

func (s *Service) close(ctx context.Context, bot ports.BotID, p pending) error {
	partial, err := s.codexPartial(ctx, bot, p)
	if err != nil {
		slog.Debug("partial Codex reply could not be captured during interruption", "bot", bot, "turn", p.turnID, "error", err)
	}
	var applied bool
	var notes []db.Message
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		notes = nil
		var err error
		if applied, err = db.FailInFlightTurn(ctx, q, p.turnID, db.FailKeepDelivery); err != nil {
			return err
		}
		if applied && p.note == db.StopTurnReason {
			if _, err := q.ExecContext(ctx, "UPDATE turns SET stop_reason=? WHERE id=?", db.StopTurnReason, p.turnID); err != nil {
				return err
			}
		}
		note := func(m messages.NewMessage) error {
			row, err := messages.InsertTx(ctx, q, m)
			if err != nil {
				return err
			}
			notes = append(notes, row)
			return nil
		}
		if applied {
			conv, err := conversationOf(ctx, q, p.turnID)
			if err != nil {
				return err
			}
			if partial != nil {
				answered, err := rowExists(ctx, q, "SELECT 1 FROM messages WHERE turn_id = ? AND role = 'assistant'", p.turnID)
				if err != nil {
					return err
				}
				if !answered {
					id := p.turnID
					if err := note(messages.NewMessage{ConversationID: conv, TurnID: &id, Role: "assistant", Content: partial.reply, Source: "terminal_fallback", Incomplete: true, Snapshot: &partial.snapshot}); err != nil {
						return err
					}
				}
			}
			if err := note(systemNote(conv, p.turnID, p.note)); err != nil {
				return err
			}
		}
		if p.next == nil {
			return nil
		}
		res, err := q.ExecContext(ctx, "UPDATE turns SET run_id=? WHERE id=? AND run_id IS NULL AND status='in_flight' AND NOT EXISTS (SELECT 1 FROM turns WHERE run_id=? AND status='in_flight') AND EXISTS (SELECT 1 FROM runs WHERE id=? AND state='running')",
			p.runID, p.next.id, p.runID, p.runID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return err
		}
		failed, err := db.FailInFlightTurn(ctx, q, p.next.id, db.FailKeepDelivery)
		if err != nil || !failed {
			return err
		}
		conv, err := conversationOf(ctx, q, p.next.id)
		if err != nil {
			return err
		}
		return note(systemNote(conv, p.next.id, unboundSendNowFailed))
	})
	if err != nil {
		return err
	}
	if applied {
		if err := s.d.Turns.ClearAgyBusyForFailedTurn(ctx, p.turnID); err != nil {
			slog.Warn("could not clear the agy busy evidence of an interrupted turn", "bot", bot, "turn", p.turnID, "error", err)
		}
	}
	for _, m := range notes {
		s.d.Events.EmitMessageAdded(ctx, bot, m)
	}
	if p.next != nil {
		if p.next.delivery != nil {
			s.d.Turns.RecordDelivery(ctx, bot, p.next.id, *p.next.delivery, p.next.at)
		}
		s.d.Events.EmitTurn(ctx, p.next.id)
	}
	s.d.Events.EmitTurn(ctx, p.turnID)
	return nil
}

func rowExists(ctx context.Context, q db.CoreConn, stmt string, args ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return false, err
	}
	found := rows.Next()
	return found, errors.Join(rows.Err(), rows.Close())
}

func (s *Service) codexPartial(ctx context.Context, botID ports.BotID, p pending) (*partialReply, error) {
	bot, err := fetch[db.Bot](ctx, s, botID)
	if err != nil || bot == nil || bot.Kind != "codex" {
		return nil, err
	}
	run, err := fetch[db.Run](ctx, s, p.runID)
	if err != nil || run == nil || run.PaneID == nil {
		return nil, err
	}
	c, err := s.clientForRun(ctx, *run)
	if err != nil {
		return nil, nil
	}
	read, err := c.h.PaneRead(ctx, c.fence, c.session, *run.PaneID, scanSource, 200)
	if err != nil {
		return nil, err
	}
	sent, err := s.d.Turns.TurnEchoTexts(ctx, p.turnID)
	if err != nil {
		return nil, err
	}
	reply, ok := s.d.Turns.CodexPartialReply(read.Text, sent)
	if !ok {
		return nil, nil
	}
	return &partialReply{reply: reply, snapshot: read.Text}, nil
}

func (s *Service) AdoptInterruptedOnRestart(ctx context.Context, run db.Run, turn db.Turn) (bool, error) {
	bot, err := fetch[db.Bot](ctx, s, run.BotID)
	if err != nil || bot == nil {
		return false, err
	}
	sent, err := s.d.Turns.TurnEchoTexts(ctx, turn.ID)
	if err != nil {
		return false, err
	}
	if len(sent) == 0 || !s.logInterruptedAfter(ctx, *bot, run, sent) {
		return false, nil
	}
	if err := s.CloseTurn(ctx, run.BotID, run.ID, turn.ID, restartInterruptNote); err != nil {
		return false, err
	}
	slog.Warn("this turn was interrupted before the restart; closed it from the session log", "run", run.ID, "turn", turn.ID)
	return true, nil
}

func (s *Service) queryStrings(ctx context.Context, columns int, stmt string, args ...any) (out [][]string, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			row := make([]string, columns)
			ptrs := make([]any, columns)
			for i := range row {
				ptrs[i] = &row[i]
			}
			if err := rows.Scan(db.StrictDests(ptrs...)...); err != nil {
				return err
			}
			out = append(out, row)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) withAdoptableBot(ctx context.Context, bot ports.BotID, fn func(context.Context) bool) bool {
	b, err := fetch[db.Bot](ctx, s, bot)
	if err != nil || b == nil {
		return false
	}
	if kinds.IsAPI(b.Kind) {
		return true
	}
	guard, err := s.d.Locks.LockBot(ctx, bot)
	if err != nil {
		return false
	}
	defer guard.Unlock()
	if ctx.Err() != nil {
		return false
	}
	return fn(context.WithoutCancel(ctx))
}

func (s *Service) AdoptTurnsOfEndedRuns(ctx context.Context, boot string) bool {
	rows, err := s.queryStrings(ctx, 4, "SELECT t.id, t.run_id, c.bot_id, r.state FROM turns t JOIN runs r ON r.id = t.run_id JOIN conversations c ON c.id = t.conversation_id WHERE t.status = 'in_flight' AND r.state NOT IN ('starting','running','stopping') AND (r.ended_at IS NULL OR r.ended_at <= ?)", boot)
	if err != nil {
		slog.Warn("could not look for in-flight turns left on ended runs", "error", err)
		return false
	}
	done := true
	for _, row := range rows {
		turn, run, bot, state := row[0], row[1], row[2], row[3]
		ok := s.withAdoptableBot(ctx, bot, func(ctx context.Context) bool {
			note := fmt.Sprintf("這一回合的 run 已經結束（%s），當時沒能把回合收掉；daemon 重啟時補收。", state)
			if err := s.CloseTurn(ctx, bot, run, turn, note); err != nil {
				slog.Warn("could not close a turn left in flight on an ended run", "turn", turn, "error", err)
				return false
			}
			slog.Warn("closed a turn left in flight on an ended run", "turn", turn, "run", run, "state", state)
			return true
		})
		done = done && ok
	}
	return s.adoptCutOffFirstSends(ctx, boot) && done
}

const cutOffFirstSendSQL = "SELECT t.id, c.bot_id FROM turns t JOIN runs r ON r.id=t.run_id JOIN conversations c ON c.id=t.conversation_id\n" +
	"          WHERE t.awaits_start=1 AND t.status='failed' AND t.delivery='pending' AND t.created_at<=? AND r.ended_at IS NOT NULL\n" +
	"            AND EXISTS (SELECT 1 FROM turns w WHERE w.conversation_id=t.conversation_id AND w.status='queued' AND w.awaits_start=1 AND w.created_at<=r.ended_at)"

func (s *Service) adoptCutOffFirstSends(ctx context.Context, boot string) bool {
	rows, err := s.queryStrings(ctx, 2, cutOffFirstSendSQL, boot)
	if err != nil {
		slog.Warn("could not look for first sends cut off by a restart after their run ended", "error", err)
		return false
	}
	done := true
	for _, row := range rows {
		turn, bot := row[0], row[1]
		ok := s.withAdoptableBot(ctx, bot, func(ctx context.Context) bool {
			var waiters []string
			if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
				if _, err := q.ExecContext(ctx, "UPDATE turns SET delivery='unknown' WHERE id=? AND delivery='pending'", turn); err != nil {
					return err
				}
				var err error
				waiters, err = turnctl.WaitersFollowTurn(ctx, q, turn)
				return err
			}); err != nil {
				slog.Warn("could not settle a first send cut off by a restart", "turn", turn, "error", err)
				return false
			}
			for _, id := range append(waiters, turn) {
				s.d.Events.EmitTurn(ctx, id)
			}
			s.d.Queue.RevokeOrphanedQueuedTurns(ctx, bot, "它的 run 已經結束")
			return true
		})
		done = done && ok
	}
	return done
}

const unboundSendNowUnknown = "插隊送出途中 daemon 停了：送出鍵有沒有生效不知道。正在跑的那一回合沒有被收掉；這一句若真的送出去了，回覆會以外部回合出現。"

func (s *Service) AdoptUnboundSendNows(ctx context.Context, boot string) bool {
	rows, err := s.queryStrings(ctx, 4, "SELECT t.id, t.conversation_id, c.bot_id, CAST(t.claimed_from_queue AS TEXT) FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE t.status = 'in_flight' AND t.run_id IS NULL AND t.created_at <= ?", boot)
	if err != nil {
		slog.Warn("could not look for send-now turns left unbound by a restart", "error", err)
		return false
	}
	done := true
	for _, row := range rows {
		turn, conv, bot := row[0], row[1], row[2]
		ok := s.withAdoptableBot(ctx, bot, func(ctx context.Context) bool {
			if row[3] == "1" {
				return s.adoptReplaced(ctx, turn, conv, bot)
			}
			return s.adoptUnbound(ctx, turn, conv, bot)
		})
		done = done && ok
	}
	return done
}

const ReplacedUnknownNote = "現在插入的途中沒能記下結果：這一則不再排隊，不知道有沒有送出去。請先看終端再決定要不要重送。"

func closeReplacedTx(ctx context.Context, q db.CoreConn, turn, delivery string) error {
	if _, err := db.FailInFlightTurn(ctx, q, turn, db.FailKeepDelivery); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, "UPDATE turns SET delivery=?, next_flush_at=NULL WHERE id=?", delivery, turn)
	return err
}

func CloseReplacedUnknownTx(ctx context.Context, q db.CoreConn, conv, turn string) (*db.Message, error) {
	if err := closeReplacedTx(ctx, q, turn, "unknown"); err != nil {
		return nil, err
	}
	m, err := messages.InsertTx(ctx, q, systemNote(conv, turn, ReplacedUnknownNote))
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *Service) adoptReplaced(ctx context.Context, turn, conv, bot string) bool {
	var note *db.Message
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		held, err := turnctl.HeldForSendNow(ctx, q, turn)
		if err != nil || !held {
			return err
		}
		recorded, err := turnctl.SendNowReplacementRecorded(ctx, q, turn)
		if err != nil {
			return err
		}
		if !recorded {
			note, err = CloseReplacedUnknownTx(ctx, q, conv, turn)
			return err
		}
		return closeReplacedTx(ctx, q, turn, "failed")
	})
	if err != nil {
		slog.Warn("could not close a queued message whose send-now a restart cut off", "turn", turn, "error", err)
		return false
	}
	if note != nil {
		s.d.Events.EmitMessageAdded(ctx, bot, *note)
	}
	s.d.Events.EmitTurn(ctx, turn)
	return true
}

func (s *Service) adoptUnbound(ctx context.Context, turn, conv, bot string) bool {
	landed, err := s.adoptLandedSendNow(ctx, bot, turn)
	if err != nil {
		slog.Warn("a send-now landed before the restart but its bookkeeping cannot be written yet", "turn", turn, "error", err)
		return false
	}
	if landed {
		slog.Warn("a send-now had landed before the daemon stopped; finished closing the turn it interrupted", "turn", turn, "bot", bot)
		return true
	}
	var note *db.Message
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		applied, err := db.FailInFlightTurn(ctx, q, turn, db.FailKeepDelivery)
		if err != nil || !applied {
			return err
		}
		if _, err := q.ExecContext(ctx, "UPDATE turns SET delivery='unknown' WHERE id=?", turn); err != nil {
			return err
		}
		m, err := messages.InsertTx(ctx, q, systemNote(conv, turn, unboundSendNowUnknown))
		note = &m
		return err
	})
	if err != nil {
		slog.Warn("could not close a send-now left unbound by a restart", "turn", turn, "error", err)
		return false
	}
	if note != nil {
		slog.Warn("a send-now was mid-delivery when the daemon stopped; closed it as unknown", "turn", turn, "bot", bot)
		s.d.Events.EmitMessageAdded(ctx, bot, *note)
		s.d.Events.EmitTurn(ctx, turn)
	}
	return true
}

func (s *Service) adoptLandedSendNow(ctx context.Context, botID, turnID string) (bool, error) {
	bot, err := fetch[db.Bot](ctx, s, botID)
	if err != nil || bot == nil {
		return false, err
	}
	run, err := s.activeRun(ctx, botID)
	if err != nil || run == nil {
		return false, err
	}
	turn, err := fetch[db.Turn](ctx, s, turnID)
	if err != nil || turn == nil || turn.PromptText == nil {
		return false, err
	}
	since, ok := rstime.ParseRFC3339(turn.CreatedAt)
	if !ok || !s.logShowsPromptSince(ctx, *bot, *run, *turn.PromptText, since.Instant) {
		return false, nil
	}
	interrupted, err := s.inFlight(ctx, run.ID)
	if err != nil || interrupted == nil {
		return false, err
	}
	p := pending{runID: run.ID, turnID: interrupted.ID, note: SendNowNote,
		next: &newTurn{id: turnID, delivery: &DeliveryRecord{Stored: "ok", Verified: true}, at: db.Now()}}
	if err := s.close(ctx, botID, p); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) scheduleRetry(bot ports.BotID) {
	s.d.Tasks.Go(context.Background(), "interrupt-settle-retry", func(ctx context.Context) {
		for _, delay := range retryDelays {
			if s.d.Clock.Sleep(ctx, delay) != nil || ctx.Err() != nil {
				return
			}
			if !slices.ContainsFunc(s.pending(bot), func(p pending) bool { return p.stage == owedStage || p.escAt != nil }) {
				return
			}
			if err := s.settleRetry(ctx, bot); err != nil {
				slog.Warn("打斷的收尾還是寫不進去；稍後再試", "bot", bot, "error", err)
			}
		}
	})
}

func uncommittedInterrupt(run ports.RunID, turn ports.TurnID, cause error) *ports.LcError {
	var detail any
	if cause != nil {
		detail = cause.Error()
	}
	return &ports.LcError{Kind: ports.LcUncommitted, Body: map[string]any{
		"error": "interrupt_state_uncommitted", "run_id": run, "turn_id": turn, "esc_sent": true, "retryable": true,
		"message": "Esc 已經送進去了，回合的狀態還沒寫成；daemon 會自己補上，也可以帶同一個 turn_id 重試（不會再按一次 Esc）。",
		"detail":  detail,
	}}
}
