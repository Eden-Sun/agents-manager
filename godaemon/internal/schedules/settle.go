package schedules

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

type turnRow struct {
	status, delivery string
	stopReason       *string
}

func (a turnRow) equal(b *turnRow) bool {
	if b == nil {
		return false
	}
	if a.status != b.status || a.delivery != b.delivery {
		return false
	}
	if a.stopReason == nil || b.stopReason == nil {
		return a.stopReason == nil && b.stopReason == nil
	}
	return *a.stopReason == *b.stopReason
}

type replyRow struct{ id, content string }

func loadTurn(ctx context.Context, q db.CoreConn, turnID *string) (*turnRow, error) {
	if turnID == nil {
		return nil, nil
	}
	var t turnRow
	found, err := scanOne(ctx, q, "SELECT status, delivery, stop_reason FROM turns WHERE id = ?", []any{*turnID}, &t.status, &t.delivery, &t.stopReason)
	if err != nil || !found {
		return nil, err
	}
	return &t, nil
}

func loadReply(ctx context.Context, q db.CoreConn, turnID *string) (*replyRow, error) {
	if turnID == nil {
		return nil, nil
	}
	var r replyRow
	found, err := scanOne(ctx, q, "SELECT m.id, m.content FROM messages m WHERE m.turn_id = ? AND m.role = 'assistant' AND m.rewound_at IS NULL "+db.TurnReplyOrderSQL, []any{*turnID}, &r.id, &r.content)
	if err != nil || !found {
		return nil, err
	}
	return &r, nil
}

func limitError(stop string) string {
	if stop == "time_limit" {
		return "API 回合達到時間上限，模型沒有做完就收尾（未完成；回覆 continue 可接著做）"
	}
	return "API 回合達到呼叫上限，任務沒有做完（未完成；回覆 continue 可接著做）"
}

func sameReply(a, b *replyRow) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.id == b.id && a.content == b.content
}

func sameID(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

const settleModelBudget = outcomeTimeout

func Settle(ctx context.Context, store *db.CoreStore, now string, model schedcore.Model) ([]Transition, error) {
	return settleWithin(ctx, store, now, model, settleModelBudget)
}

func settleWithin(ctx context.Context, store *db.CoreStore, now string, model schedcore.Model, budget time.Duration) ([]Transition, error) {
	var queued []Occurrence
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		queued, err = queryOccurrences(ctx, q, "WHERE status = 'queued'")
		return err
	}); err != nil {
		return nil, err
	}
	var out []Transition
	var errs []error
	started, asked := time.Now(), false
	mayAsk := func() bool {
		if asked && time.Since(started) >= budget {
			return false
		}
		asked = true
		return true
	}
	for _, occ := range queued {
		tr, err := settleOne(ctx, store, occ, now, model, mayAsk)
		if err != nil {
			errs = append(errs, fmt.Errorf("occurrence %s：%w", occ.ID, err))
			continue
		}
		if tr != nil {
			out = append(out, *tr)
		}
	}
	return out, errors.Join(errs...)
}

func settleOne(ctx context.Context, store *db.CoreStore, occ Occurrence, now string, model schedcore.Model, mayAsk func() bool) (*Transition, error) {
	var (
		turn   *turnRow
		reply  *replyRow
		errTxt *string
		next   string
		limit  bool
	)
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		if turn, err = loadTurn(ctx, q, occ.TurnID); err != nil {
			return err
		}
		reply, err = loadReply(ctx, q, occ.TurnID)
		return err
	}); err != nil {
		return nil, err
	}
	next, errTxt, limit = classifyTurn(turn)
	if next == "" {
		return nil, nil
	}
	if next == "unknown" && occ.Source == "dry_run" {
		msg := "試跑的送出結果不明，已暫停正式排程（不會自動重送）；確認後再手動啟用"
		errTxt = &msg
	}
	if asksModel(next, limit, reply, model) && !mayAsk() {
		return nil, nil
	}
	outcome := settleOutcome(ctx, next, limit, reply, model)
	ctx, stop := claudeapi.PersistContext(ctx)
	defer stop()
	dryRun := occ.Source == "dry_run"
	content := ""
	if reply != nil {
		content = reply.content
	} else if errTxt != nil {
		content = *errTxt
	}
	summary := schedcore.Summary(content)
	var (
		committed bool
		tr        Transition
	)
	err := store.Write(ctx, func(q db.CoreConn) error {
		cur, err := GetOccurrence(ctx, q, occ.ID)
		if err != nil || cur == nil || cur.Status != "queued" || !sameID(cur.TurnID, occ.TurnID) || cur.AttemptNo != occ.AttemptNo {
			return err
		}
		sched, err := GetSchedule(ctx, q, occ.ScheduleID)
		if err != nil || sched == nil {
			return err
		}
		curTurn, err := loadTurn(ctx, q, occ.TurnID)
		if err != nil {
			return err
		}
		if (turn == nil) != (curTurn == nil) || (turn != nil && !turn.equal(curTurn)) {
			return nil
		}
		curReply, err := loadReply(ctx, q, occ.TurnID)
		if err != nil {
			return err
		}
		if !sameReply(reply, curReply) {
			return nil
		}
		var last *string
		if reply != nil {
			last = &reply.id
		}
		retry := RetryAt(sched, cur, outcome, now)
		runner, err := stripForkedRun(cur.RunnerJSON)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO schedule_attempts (occurrence_id, attempt_no, turn_id, reply_message_id, outcome, outcome_summary, finished_at, started_at, runner_json) VALUES (?,?,?,?,?,?,?,?,?)`,
			occ.ID, occ.AttemptNo, occ.TurnID, last, outcome, summary, now, cur.AttemptStartedAt, runner); err != nil {
			return fmt.Errorf("insert schedule attempt：%w", err)
		}
		if retry != nil {
			if _, err := q.ExecContext(ctx, "UPDATE schedule_occurrences SET attempt_started_at = NULL, runner_json = NULL WHERE id = ?", occ.ID); err != nil {
				return err
			}
		}
		status := next
		if retry != nil {
			status = "pending"
		}
		notified := int64(0)
		if retry == nil {
			notified = 1
		}
		var replyID *string
		if retry == nil {
			replyID = last
		}
		attempt := occ.AttemptNo
		if retry != nil {
			attempt++
		}
		if _, err := q.ExecContext(ctx, `UPDATE schedule_occurrences SET status = ?, error = ?, waiting_reason = NULL, notified = ?, outcome = ?, outcome_summary = ?, reply_message_id = ?, next_retry_at = ?, attempt_no = ?, turn_id = CASE WHEN ? IS NOT NULL THEN NULL ELSE turn_id END, updated_at = ? WHERE id = ?`,
			status, errTxt, notified, outcome, summary, replyID, retry, attempt, retry, now, occ.ID); err != nil {
			return err
		}
		if next == "unknown" {
			if _, err := q.ExecContext(ctx, "UPDATE schedules SET enabled = 0, updated_at = ? WHERE id = ?", now, sched.ID); err != nil {
				return err
			}
		}
		notify := sched.Notify
		if dryRun {
			notify = "none"
			if next == "unknown" {
				notify = "failure"
			}
		}
		tr = Transition{
			ScheduleID: sched.ID, ScheduleName: sched.Name, ScheduleCode: sched.Code(), ProjectID: sched.ProjectID,
			OccurrenceID: occ.ID, Status: next, Notify: notify, Error: errTxt, BotID: occ.BotID,
			ClearAfter: sched.ClearAfter == 1 && retry == nil, Outcome: outcome, AttemptNo: occ.AttemptNo,
		}
		committed = true
		return nil
	})
	if err != nil || !committed {
		return nil, err
	}
	return &tr, nil
}

func classifyTurn(t *turnRow) (next string, errTxt *string, limit bool) {
	if t == nil {
		msg := "綁定的 turn 已不存在"
		return "cancelled", &msg, false
	}
	completed := t.status == "completed" || t.status == "completed_fallback"
	unknownMsg := "送出結果不明，請人工確認；不會自動重送"
	switch {
	case completed && t.delivery == "ok" && t.stopReason != nil:
		msg := limitError(*t.stopReason)
		return "failed", &msg, true
	case completed && t.delivery == "ok":
		return "done", nil, false
	case completed, t.status == "failed" && t.delivery == "unknown":
		return "unknown", &unknownMsg, false
	case t.status == "failed":
		msg := "回合失敗或已撤回"
		return "failed", &msg, false
	}
	return "", nil, false
}

func asksModel(next string, limit bool, reply *replyRow, model schedcore.Model) bool {
	return model != nil && !limit && reply != nil && (next == "done" || next == "failed")
}

func settleOutcome(ctx context.Context, next string, limit bool, reply *replyRow, model schedcore.Model) string {
	if limit {
		return "failed"
	}
	if next == "done" || (next == "failed" && reply != nil) {
		text := ""
		if reply != nil {
			text = reply.content
		}
		return schedcore.Classify(ctx, model, text)
	}
	if next == "failed" {
		return "failed"
	}
	return "unknown"
}

func OccurrenceView(ctx context.Context, q db.CoreConn, occ *Occurrence) (map[string]any, error) {
	turn, err := loadTurnDetail(ctx, q, occ.TurnID)
	if err != nil {
		return nil, err
	}
	v := occurrenceMap(occ)
	attempts, hasCurrent, done, err := attemptsOf(ctx, q, occ)
	if err != nil {
		return nil, err
	}
	v["attempts"] = attempts
	v["runner"] = RunnerValue(occ.RunnerJSON)
	open := occ.Status == "pending" || occ.Status == "queued"
	var runningSince *string
	if occ.AttemptStartedAt != nil {
		if open {
			runningSince = occ.AttemptStartedAt
		} else if !hasCurrent {
			if ms, ok := spanMS(*occ.AttemptStartedAt, occ.UpdatedAt); ok {
				done = addMS(done, ms)
			}
		}
	}
	v["started_at"] = strOrNil(occ.FirstStartedAt)
	if done != nil {
		v["duration_ms"] = *done
	} else if runningSince != nil {
		v["duration_ms"] = int64(0)
	} else {
		v["duration_ms"] = nil
	}
	v["running_since"] = strOrNil(runningSince)
	v["turn_status"] = strOrNil(turn.status)
	v["turn_delivery"] = strOrNil(turn.delivery)
	v["turn_start_error"] = strOrNil(turn.startError)
	v["turn_awaits_start"] = int64OrNil(turn.awaitsStart)
	return v, nil
}

type turnDetail struct {
	status, delivery *string
	startError       *string
	awaitsStart      *int64
}

func loadTurnDetail(ctx context.Context, q db.CoreConn, turnID *string) (turnDetail, error) {
	var d turnDetail
	if turnID == nil {
		return d, nil
	}
	var s, dl string
	var se *string
	var aw int64
	found, err := scanOne(ctx, q, "SELECT status, delivery, start_error, awaits_start FROM turns WHERE id = ?", []any{*turnID}, &s, &dl, &se, &aw)
	if err != nil || !found {
		return d, err
	}
	d.status, d.delivery, d.startError, d.awaitsStart = &s, &dl, se, &aw
	return d, nil
}

func addMS(acc *int64, ms int64) *int64 {
	v := ms
	if acc != nil {
		v += *acc
	}
	return &v
}

func attemptsOf(ctx context.Context, q db.CoreConn, occ *Occurrence) ([]map[string]any, bool, *int64, error) {
	rows, err := q.QueryContext(ctx, "SELECT attempt_no, turn_id, reply_message_id, outcome, outcome_summary, finished_at, started_at, runner_json FROM schedule_attempts WHERE occurrence_id = ? ORDER BY attempt_no", occ.ID)
	if err != nil {
		return nil, false, nil, err
	}
	defer rows.Close()
	list := []map[string]any{}
	hasCurrent := false
	var done *int64
	for rows.Next() {
		var (
			no                    int64
			turnID, replyID, st   *string
			outcome, summary, fin string
			runner                *string
		)
		if err := rows.Scan(db.StrictDests(&no, &turnID, &replyID, &outcome, &summary, &fin, &st, &runner)...); err != nil {
			return nil, false, nil, err
		}
		var ms any
		if st != nil {
			if d, ok := spanMS(*st, fin); ok {
				done = addMS(done, d)
				ms = d
			}
		}
		hasCurrent = hasCurrent || no == occ.AttemptNo
		list = append(list, map[string]any{"attempt_no": no, "turn_id": strOrNil(turnID), "reply_message_id": strOrNil(replyID), "outcome": outcome, "outcome_summary": summary, "started_at": strOrNil(st), "finished_at": fin, "duration_ms": ms, "runner": RunnerValue(runner)})
	}
	return list, hasCurrent, done, rows.Err()
}

func RunnerValue(raw *string) any {
	if raw == nil {
		return nil
	}
	v, err := serdejson.DecodeAny(*raw)
	if err != nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		delete(m, dbview.ForkRunKey)
	}
	return v
}

func strOrNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func int64OrNil(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func occurrenceMap(o *Occurrence) map[string]any {
	return map[string]any{
		"id": o.ID, "schedule_id": o.ScheduleID, "source": o.Source, "scheduled_for": o.ScheduledFor,
		"generation": o.Generation, "bot_id": o.BotID, "prompt": o.Prompt, "slot_label": o.SlotLabel,
		"client_request_id": strOrNil(o.ClientRequestID), "status": o.Status, "waiting_reason": strOrNil(o.WaitingReason),
		"merged_count": o.MergedCount, "conversation_id": strOrNil(o.ConversationID), "turn_id": strOrNil(o.TurnID),
		"error": strOrNil(o.Error), "outcome": strOrNil(o.Outcome), "outcome_summary": strOrNil(o.OutcomeSummary),
		"reply_message_id": strOrNil(o.ReplyMessageID), "attempt_no": o.AttemptNo, "next_retry_at": strOrNil(o.NextRetryAt),
		"first_started_at": strOrNil(o.FirstStartedAt), "attempt_started_at": strOrNil(o.AttemptStartedAt),
		"created_at": o.CreatedAt, "updated_at": o.UpdatedAt,
	}
}
