package owed

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/localslash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	UncommittedError = "delivery_state_uncommitted"
	SlotTakenNote    = "放回佇列時名額已被後來的那則佔走，這一則一個字都沒送出，不再自動重送；請重送。"
	uncommittedMsg   = "這一則的送達結果還沒寫進 DB（delivery 是看到的結果）；daemon 會自己補上。用同一個 client_request_id 重問會拿到這一則的結果，不會再送一次。"

	runOfTurnSQL   = "SELECT run_id FROM turns WHERE id=?"
	convOfTurnSQL  = "SELECT conversation_id FROM turns WHERE id=?"
	setDeliverySQL = "UPDATE turns SET delivery=? WHERE id=?"
	onlyPendingSQL = " AND delivery='pending'"

	sqliteConstraintUnique     = 2067
	sqliteConstraintPrimaryKey = 1555
)

var (
	ErrMissingDeps = errors.New("owed: missing dependency")
	ErrEmptyTurn   = errors.New("owed: empty turn id")

	retryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
		15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second}
)

type DeliveryMarker interface {
	MarkDelivery(ctx context.Context, turnID string, rec stop.DeliveryRecord, at string) error
}

type LateProof interface {
	ArmAfterOwedWrite(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
}

type Queue interface {
	PutBack(ctx context.Context, bot ports.BotID, conv string, turn ports.TurnID, reason, waitKey string) error
	ReleaseClaim(ctx context.Context, bot ports.BotID, turn ports.TurnID, until string) error
}

type Events interface {
	EmitTurn(ctx context.Context, turn ports.TurnID)
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
}

type Deps struct {
	Store     *db.CoreStore
	Locks     ports.BotLock
	Clock     ports.Clock
	Tasks     ports.BgTasks
	Marker    DeliveryMarker
	LateProof LateProof
	Queue     Queue
	Events    Events
}

type writeKind int

const (
	writeNone writeKind = iota
	writeDelivered
	writeClosed
	writePutBack
	writeRelease
)

type write struct {
	kind     writeKind
	rec      stop.DeliveryRecord
	at       string
	delivery string
	note     string
	conv     string
	reason   string
	waitKey  string
	until    string
}

func (w write) answer() string {
	switch w.kind {
	case writeDelivered:
		if w.rec.Stored == "ok" && !w.rec.Verified {
			return "unverified"
		}
		return w.rec.Stored
	case writeClosed:
		return w.delivery
	case writePutBack, writeRelease:
		return "queued"
	case writeNone:
	}
	return "unknown"
}

type entry struct {
	turn ports.TurnID
	w    write
}

type Service struct {
	d      Deps
	mu     sync.Mutex
	ledger map[ports.BotID][]entry

	afterRecord func(bot ports.BotID)
}

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Locks == nil || d.Clock == nil || d.Tasks == nil || d.Marker == nil || d.LateProof == nil || d.Queue == nil || d.Events == nil {
		return nil, ErrMissingDeps
	}
	return &Service{d: d, ledger: map[ports.BotID][]entry{}}, nil
}

func (s *Service) RetainBots(live []ports.BotID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.ledger {
		if !slices.Contains(live, id) {
			delete(s.ledger, id)
		}
	}
}

func (s *Service) owed(bot ports.BotID) []entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ledger[bot])
}

func (s *Service) record(bot ports.BotID, e entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := slices.DeleteFunc(s.ledger[bot], func(x entry) bool { return x.turn == e.turn })
	s.ledger[bot] = append(list, e)
}

func (s *Service) forget(bot ports.BotID, turn ports.TurnID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := slices.DeleteFunc(s.ledger[bot], func(x entry) bool { return x.turn == turn })
	if len(list) == 0 {
		delete(s.ledger, bot)
		return
	}
	s.ledger[bot] = list
}

func (s *Service) Answer(turn ports.TurnID) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, list := range s.ledger {
		for _, e := range list {
			if e.turn == turn {
				return e.w.answer(), true
			}
		}
	}
	return "", false
}

func (s *Service) Owes(bot ports.BotID) int { return len(s.owed(bot)) }

func (s *Service) Delivered(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord) error {
	return s.DeliveredAt(ctx, bot, turn, rec, db.Now())
}

func (s *Service) DeliveredAt(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord, at string) error {
	_, err := s.owe(ctx, bot, entry{turn: turn, w: write{kind: writeDelivered, rec: rec, at: at}})
	return err
}

func (s *Service) Closed(ctx context.Context, bot ports.BotID, turn ports.TurnID, delivery, note string) (bool, error) {
	return s.owe(ctx, bot, entry{turn: turn, w: write{kind: writeClosed, delivery: delivery, note: note}})
}

func (s *Service) PutBack(ctx context.Context, bot ports.BotID, conv string, turn ports.TurnID, reason, waitKey string) error {
	_, err := s.owe(ctx, bot, entry{turn: turn, w: write{kind: writePutBack, conv: conv, reason: reason, waitKey: waitKey}})
	return err
}

func (s *Service) ReleaseClaim(ctx context.Context, bot ports.BotID, turn ports.TurnID, until string) error {
	_, err := s.owe(ctx, bot, entry{turn: turn, w: write{kind: writeRelease, until: until}})
	return err
}

func (s *Service) CloseOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, delivery, note string) (bool, error) {
	return s.Closed(ctx, bot, turn, delivery, note)
}

func (s *Service) PutBackOwed(ctx context.Context, bot ports.BotID, conv string, turn ports.TurnID, reason, waitKey string) error {
	return s.PutBack(ctx, bot, conv, turn, reason, waitKey)
}

func (s *Service) ReleaseClaimOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, until string) error {
	return s.ReleaseClaim(ctx, bot, turn, until)
}

func (s *Service) DeliveredOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord) error {
	return s.Delivered(ctx, bot, turn, rec)
}

func (s *Service) RecordDelivery(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord, at string) {
	_ = s.DeliveredAt(ctx, bot, turn, rec, at)
}

func (s *Service) SettleOwedDeliveries(ctx context.Context, bot ports.BotID) error {
	return s.SettleLocked(ctx, bot)
}

func (s *Service) owe(ctx context.Context, bot ports.BotID, e entry) (bool, error) {
	if e.turn == "" {
		return false, ErrEmptyTurn
	}
	ctx = context.WithoutCancel(ctx)
	if e.w.kind == writeDelivered {
		for _, x := range s.owed(bot) {
			if x.turn == e.turn && x.w.kind == writeDelivered && x.w.at < e.w.at {
				e.w.at = x.w.at
				break
			}
		}
	}
	applied, err := s.write(ctx, bot, e)
	if err == nil {
		s.forget(bot, e.turn)
		return applied, nil
	}
	slog.Warn("prompt 送出（或確定沒送出）之後，結果卻寫不進 DB：記成欠著，之後補", "bot", bot, "turn", e.turn, "error", err)
	s.record(bot, e)
	s.scheduleRetry(bot)
	if s.afterRecord != nil {
		s.afterRecord(bot)
	}
	return false, err
}

func (s *Service) SettleLocked(ctx context.Context, bot ports.BotID) error {
	ctx = context.WithoutCancel(ctx)
	var failed error
	for _, e := range s.owed(bot) {
		_, err := s.write(ctx, bot, e)
		if err == nil {
			err = s.finishLocalSlash(ctx, bot, e)
		}
		if err != nil {
			slog.Warn("欠著的送達結果還是寫不進去", "bot", bot, "turn", e.turn, "error", err)
			if failed == nil {
				failed = err
			}
			continue
		}
		slog.Info("補上了欠著的送達結果", "bot", bot, "turn", e.turn)
		s.forget(bot, e.turn)
	}
	return failed
}

func (s *Service) finishLocalSlash(ctx context.Context, bot ports.BotID, e entry) error {
	cmd := e.w.rec.LocalCommand
	if e.w.kind != writeDelivered || cmd == "" {
		return nil
	}
	note, err := localslash.Complete(ctx, s.d.Store, e.turn, e.w.rec.LocalRun, localslash.DoneNote(cmd))
	if err != nil || note == nil {
		return err
	}
	s.d.Events.EmitMessageAdded(ctx, bot, *note)
	s.d.Events.EmitTurn(ctx, e.turn)
	return nil
}

func (s *Service) settle(ctx context.Context, bot ports.BotID) error {
	guard, err := s.d.Locks.LockBot(ctx, bot)
	if err != nil {
		return err
	}
	defer guard.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.SettleLocked(ctx, bot)
}

func (s *Service) write(ctx context.Context, bot ports.BotID, e entry) (bool, error) {
	applied := true
	switch e.w.kind {
	case writeDelivered:
		var run *string
		if e.w.rec.Stored == "unknown" {
			if err := s.d.Store.Read(func(q db.CoreConn) error {
				_, err := queryOne(ctx, q, runOfTurnSQL, e.turn, &run)
				return err
			}); err != nil {
				return false, err
			}
		}
		if err := s.d.Marker.MarkDelivery(ctx, string(e.turn), e.w.rec, e.w.at); err != nil {
			return false, err
		}
		if run != nil {
			s.d.LateProof.ArmAfterOwedWrite(ctx, ports.RunID(*run), bot, e.turn)
		}
	case writeClosed:
		var added *db.Message
		var waiters []string
		err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
			out, err := turnctl.FailOn(ctx, q, string(e.turn), turnctl.DeliveryKeep, e.w.note)
			if err != nil {
				return err
			}
			applied = out.Kind == turnctl.Applied
			stmt := setDeliverySQL
			if !applied {
				stmt += onlyPendingSQL
			}
			if _, err := q.ExecContext(ctx, stmt, e.w.delivery, e.turn); err != nil {
				return err
			}
			if waiters, err = turnctl.WaitersFollowTurn(ctx, q, string(e.turn)); err != nil {
				return err
			}
			if !applied || e.w.note == "" {
				return nil
			}
			var conv string
			found, err := queryOne(ctx, q, convOfTurnSQL, e.turn, &conv)
			if err != nil {
				return err
			}
			if !found {
				return sql.ErrNoRows
			}
			turn := string(e.turn)
			m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, TurnID: &turn, Role: "system", Content: e.w.note, Source: "system"})
			if err != nil {
				return err
			}
			added = &m
			return nil
		})
		if err != nil {
			return false, err
		}
		if added != nil {
			s.d.Events.EmitMessageAdded(ctx, bot, *added)
		}
		for _, id := range waiters {
			s.d.Events.EmitTurn(ctx, id)
		}
	case writePutBack, writeRelease:
		var err error
		if e.w.kind == writePutBack {
			err = s.d.Queue.PutBack(ctx, bot, e.w.conv, e.turn, e.w.reason, e.w.waitKey)
		} else {
			err = s.d.Queue.ReleaseClaim(ctx, bot, e.turn, e.w.until)
		}
		if isUniqueViolation(err) {
			slog.Warn("放回佇列時名額已被後來的那則佔走：改收成 failed", "bot", bot, "turn", e.turn, "error", err)
			return s.write(ctx, bot, entry{turn: e.turn, w: write{kind: writeClosed, delivery: "failed", note: SlotTakenNote}})
		}
		if err != nil {
			return false, err
		}
	case writeNone:
		return false, errors.New("owed: empty write")
	}
	s.d.Events.EmitTurn(ctx, e.turn)
	return applied, nil
}

func queryOne(ctx context.Context, q db.CoreConn, stmt string, arg any, dest any) (bool, error) {
	rows, err := q.QueryContext(ctx, stmt, arg)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(db.StrictDests(dest)...); err != nil {
		return false, err
	}
	return true, rows.Close()
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	c := db.SQLiteExtendedCode(err)
	return c == sqliteConstraintUnique || c == sqliteConstraintPrimaryKey
}

func (s *Service) scheduleRetry(bot ports.BotID) {
	s.d.Tasks.Go(context.Background(), "owed-delivery-retry", func(ctx context.Context) {
		for _, delay := range retryDelays {
			if s.d.Clock.Sleep(ctx, delay) != nil || ctx.Err() != nil {
				return
			}
			if len(s.owed(bot)) == 0 {
				return
			}
			if err := s.settle(ctx, bot); err != nil {
				slog.Warn("欠著的送達結果還是寫不進去；稍後再試", "bot", bot, "error", err)
			}
		}
	})
}

func Uncommitted(run *string, turn, msg, delivery string, cause error) *ports.LcError {
	var sent any
	switch delivery {
	case "ok", "unverified":
		sent = true
	case "failed", "queued":
		sent = false
	}
	var runID, detail any
	if run != nil {
		runID = *run
	}
	if cause != nil {
		detail = cause.Error()
	}
	return &ports.LcError{Kind: ports.LcUncommitted, Body: map[string]any{
		"error": UncommittedError, "run_id": runID, "turn_id": turn, "message_id": msg,
		"delivery": delivery, "sent": sent, "retryable": true, "message": uncommittedMsg, "detail": detail,
	}}
}

func (s *Service) Uncommitted(run *string, turn, msg, delivery string, cause error) *ports.LcError {
	return Uncommitted(run, turn, msg, delivery, cause)
}

func (s *Service) UncommittedAnswer(t db.Turn, msgID string) *ports.LcError {
	if t.Status != "in_flight" || t.Delivery != "pending" {
		return nil
	}
	answer, ok := s.Answer(ports.TurnID(t.ID))
	if !ok {
		answer = "unknown"
	}
	return Uncommitted(t.RunID, t.ID, msgID, answer, nil)
}
