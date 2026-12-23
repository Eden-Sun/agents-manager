package controller

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	selectTurnStatus = "SELECT status FROM turns WHERE id=?"

	selectLateReplyRow = "SELECT result, status, expects_review FROM supervisor_assignments WHERE id=?"

	writeLateReply = `UPDATE supervisor_assignments SET turn_status='completed', evidence_complete=1, result=COALESCE(result, ?), updated_at=?
              WHERE id=? AND turn_status='completed_fallback'`

	insertLateReplyEvent = `INSERT OR IGNORE INTO supervisor_inbox
                   (id, supervisor_id, event_key, assignment_id, bot_id, turn_id, kind, payload_json, state, created_at, updated_at)
                 VALUES (?,?,?,?,?,?,?,?, 'pending', ?, ?)`

	selectTurnError = `SELECT r.turn_error FROM turns t JOIN runs r ON r.id = t.run_id
          WHERE t.id = ?
            AND NOT EXISTS (SELECT 1 FROM turns n WHERE n.run_id = t.run_id AND n.id <> t.id
                              AND n.created_at > t.created_at AND n.status <> 'queued')`

	selectLateReplies = `SELECT a.* FROM supervisor_assignments a JOIN turns t ON t.id = a.turn_id
          WHERE a.supervisor_id=? AND a.turn_status='completed_fallback' AND t.status='completed'
            AND a.status NOT IN ('queued','delivered','unknown','quota_blocked')
          ORDER BY a.updated_at DESC LIMIT 50`

	lateReplyNote = "這筆交辦先前以「沒有留下回覆」（completed_fallback）通知過；這是 hook 晚到補上的真正回覆。已經 followup／改派的話，先確認那一筆還需不需要。"
)

func marshalJSON(v any) (string, error) { return serdejson.MarshalString(v) }

func (c *Controller) settle(ctx context.Context, a store.Assignment, turnStatus string, evidenceComplete bool, result, errMsg *string) bool {
	kind, payload := settleEvent(a, turnStatus, evidenceComplete, result, errMsg)
	s, err := store.SettleAndNotify(ctx, c.d.Store, a.ID, turnStatus, evidenceComplete, result, errMsg, eventKey(kind, a), kind, payload)
	if err != nil {
		c.d.Log.Warn("could not settle the assignment; it stays open", "assignment", a.ID, "error", err)
		return false
	}
	if s.Moved {
		c.emit("supervisor_changed", map[string]any{"assignment_id": a.ID, "status": "awaiting_review"})
		c.shadowSettled(ctx, a.ID, a.TargetBotID, a.TurnID, turnStatus, result)
	}
	return s.Moved
}

func (c *Controller) shadowSettled(ctx context.Context, assignmentID, botID string, turnID *string, turnStatus string, result *string) {
	if err := c.d.Judge.ShadowSettled(ctx, assignmentID, botID, turnID, turnStatus, result); err != nil {
		c.d.Log.Warn("judge shadow settle failed", "assignment", assignmentID, "error", err)
	}
}

func (c *Controller) nextReset(ctx context.Context, botID string) *string {
	t, err := c.d.Quota.NextResetForBot(ctx, botID)
	if err != nil {
		c.d.Log.Warn("cannot read the next quota reset for the bot", "bot", botID, "error", err)
		return nil
	}
	return t
}

func (c *Controller) parkQuota(ctx context.Context, a store.Assignment, hit quota.LimitHit, whereSeen string) {
	if quotaAction(a.QuotaRetries, hit.Until, c.now()).Kind == GiveUp {
		why := fmt.Sprintf("額度重送 %d 次仍被擋：%s", a.QuotaRetries, strings.TrimSpace(hit.Message))
		c.settle(ctx, a, "quota_exhausted", true, nil, &why)
		return
	}
	var reset *string
	if b, err := c.bot(ctx, a.TargetBotID); err == nil && b != nil {
		reset = c.nextReset(ctx, b.ID)
	}
	resumeAt := resumeAtFrom(c.now(), hit.Until, reset)
	why := fmt.Sprintf("帳號撞到用量上限（%s）：%s", whereSeen, strings.TrimSpace(hit.Message))
	payload := map[string]any{
		"bot_id": a.TargetBotID, "resume_at": resumeAt, "retries": a.QuotaRetries,
		"message": hit.Message, "where": whereSeen, "needs_review": false,
	}
	key := fmt.Sprintf("quota_blocked:%s:%d", a.ID, a.QuotaRetries)
	s, err := store.ParkQuotaBlocked(ctx, c.d.Store, a.ID, resumeAt, why, key, payload)
	switch {
	case err != nil:
		c.d.Log.Warn("could not park the assignment on quota_blocked", "assignment", a.ID, "error", err)
	case s.Moved:
		c.d.Log.Info("assignment 等額度回來", "assignment", a.ID, "bot", a.TargetBotID, "resume_at", resumeAt, "where", whereSeen)
		c.emit("supervisor_changed", map[string]any{"assignment_id": a.ID, "status": "quota_blocked"})
	}
}

func (c *Controller) BackfillQuotaLimits(ctx context.Context, host string, parkedBefore *time.Time) error {
	rows, err := store.QuotaBlockedAll(ctx, c.d.Store)
	if err != nil {
		return err
	}
	seeded := 0
	var unreadable error
	note := func(e error) {
		if unreadable == nil {
			unreadable = e
		}
	}
	for _, a := range rows {
		if a.ResumeAt == nil {
			continue
		}
		resumeAt := strings.TrimSpace(*a.ResumeAt)
		if resumeAt == "" || c.past(resumeAt) {
			continue
		}
		if parkedBefore != nil {
			t, ok := parseTS(a.UpdatedAt)
			if !ok || !t.Before(*parkedBefore) {
				continue
			}
		}
		b, err := c.bot(ctx, a.TargetBotID)
		if err != nil {
			note(err)
			continue
		}
		if b == nil {
			continue
		}
		var botHost string
		if err := c.d.Store.Read(func(q db.CoreConn) error {
			var err error
			botHost, err = db.BotHost(ctx, q, b.ID)
			return err
		}); err != nil {
			note(err)
			continue
		}
		if botHost != host {
			continue
		}
		identity, err := c.d.Quota.BillingIdentity(ctx, b.ID)
		if err != nil {
			note(err)
			continue
		}
		base, err := c.d.Quota.QuotaBaseForHost(ctx, host, b.Kind, identity)
		if err != nil {
			note(err)
			continue
		}
		why := fmt.Sprintf("重啟前記下的等待：%s 還在等額度", a.ID)
		var bucket *string
		if b.Kind == "claude" && a.Error != nil {
			if bk, ok := classify.BannerBucket(*a.Error); ok {
				bucket = &bk
			}
		}
		ok, err := c.d.Quota.SeedLimitHit(ctx, host, base, resumeAt, why, bucket)
		if err != nil {
			note(err)
			continue
		}
		if ok {
			seeded++
		}
	}
	if seeded > 0 {
		c.d.Log.Info("重啟回填：用 parked assignment 的 resume_at 補回 limit_hit", "host", host, "seeded", seeded)
	}
	return unreadable
}

func (c *Controller) parkedOnAnotherModelsBucket(ctx context.Context, a store.Assignment, b db.Bot) bool {
	if b.Kind != "claude" || a.Error == nil {
		return false
	}
	bucket, ok := classify.BannerBucket(*a.Error)
	if !ok {
		return false
	}
	model, err := c.d.Quota.RunningModel(ctx, b.ID)
	if err != nil {
		model = nil
	}
	return !quota.BucketBlocksModel(&bucket, model)
}

func (c *Controller) ResumeQuotaBlocked(ctx context.Context) {
	rows, err := store.QuotaBlockedAll(ctx, c.d.Store)
	if err != nil {
		c.readFailed(ctx, "resume quota-blocked assignments", err)
		return
	}
	for _, a := range rows {
		if ctx.Err() != nil {
			return
		}
		b, err := c.bot(ctx, a.TargetBotID)
		if err != nil || b == nil {
			continue
		}
		stillHit, err := c.d.Quota.TryLimitHitForBot(ctx, b.ID)
		if err != nil {
			c.d.Log.Warn("cannot tell whether the target's identity is still blocked; not resending", "assignment", a.ID, "error", err)
			continue
		}
		due := a.ResumeAt == nil || c.past(*a.ResumeAt)
		switch {
		case stillHit != nil && !due:
			continue
		case stillHit != nil && due:
			if a.QuotaRetries+1 < maxQuotaRetries {
				next := resumeAtFrom(c.now(), stillHit.Until, c.nextReset(ctx, b.ID))
				_ = store.ExtendQuotaBlocked(ctx, c.d.Store, a.ID, next)
				continue
			}
		case stillHit == nil && !due:
			if !c.parkedOnAnotherModelsBucket(ctx, a, *b) {
				parkedAt, ok := parseTS(a.UpdatedAt)
				if !ok {
					continue
				}
				cleared, err := c.d.Quota.LimitClearedSince(ctx, b.ID, parkedAt)
				if err != nil {
					c.d.Log.Warn("cannot tell whether the limit cleared since parking", "assignment", a.ID, "error", err)
					continue
				}
				if !cleared {
					continue
				}
			}
		}
		if a.TurnID != nil {
			old := *a.TurnID
			text := fmt.Sprintf("排隊中的這則沒有送出：交辦 %s 撞到額度上限，額度回來後用新的一則重送，舊的這則撤回，不會再送。", a.ID)
			if _, err := c.d.Turns.RevokeQueuedTurn(ctx, old, text); err != nil {
				c.d.Log.Error("could not revoke the old queued turn before a quota resend; not resending yet", "assignment", a.ID, "turn", old, "error", err)
				continue
			}
		}
		key := fmt.Sprintf("quota_resumed:%s:%d", a.ID, a.QuotaRetries)
		payload := map[string]any{"bot_id": a.TargetBotID, "retries": a.QuotaRetries + 1, "needs_review": false}
		s, err := store.ResumeQuotaBlocked(ctx, c.d.Store, a.ID, key, payload)
		if err != nil {
			c.d.Log.Warn("could not resume the assignment", "assignment", a.ID, "error", err)
			continue
		}
		if !s.Moved {
			continue
		}
		if stillHit != nil {
			c.d.Log.Info("等額度的次數用完：交回派送路徑收成 quota_exhausted", "assignment", a.ID, "bot", a.TargetBotID)
		} else {
			c.d.Log.Info("額度回來了，重送 assignment", "assignment", a.ID, "bot", a.TargetBotID)
		}
		c.emit("supervisor_changed", map[string]any{"assignment_id": a.ID, "status": "queued"})
		c.lockedDispatch(ctx, a.ID)
	}
}

func (c *Controller) lockedDispatch(ctx context.Context, id string) {
	unlock, err := c.d.Lock.Lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	c.Dispatch(ctx, id)
}

func (c *Controller) lastReply(ctx context.Context, q db.CoreConn, turnID string) (*string, error) {
	return scalarOptString(ctx, q, "SELECT "+db.TurnReplyContentSQL("?"), turnID)
}

func scalarOptString(ctx context.Context, q db.CoreConn, stmt string, args ...any) (*string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, sql.ErrNoRows
	}
	var v sql.NullString
	if err := rows.Scan(db.StrictDests(&v)...); err != nil {
		return nil, err
	}
	if !v.Valid {
		return nil, rows.Err()
	}
	return &v.String, rows.Err()
}

func scanOne(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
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
	if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
		return err
	}
	return rows.Err()
}

func optionalString(ctx context.Context, q db.CoreConn, stmt string, args ...any) (*string, error) {
	v, err := scalarOptString(ctx, q, stmt, args...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

func (c *Controller) LateReplyForTurn(ctx context.Context, turnID, status string) {
	if status != "completed" && status != "completed_fallback" {
		return
	}
	var a *store.Assignment
	err := c.d.Store.Read(func(q db.CoreConn) error {
		var err error
		a, err = supervisorinbox.AssignmentByTurn(ctx, q, turnID)
		return err
	})
	switch {
	case err != nil:
		c.d.Log.Warn("讀不到這一回合掛的交辦：遲到的回覆這一次寫不回去，下一輪對帳再找", "turn", turnID, "error", err)
	case a != nil:
		c.lateReply(ctx, *a, turnID)
	}
}

func (c *Controller) lateReply(ctx context.Context, a store.Assignment, turnID string) {
	if a.IsExecuting() || a.Status == "quota_blocked" || a.TurnStatus == nil || *a.TurnStatus != "completed_fallback" {
		return
	}
	var reply *string
	err := c.d.Store.Read(func(q db.CoreConn) error {
		now, err := optionalString(ctx, q, selectTurnStatus, turnID)
		if err != nil || now == nil || *now != "completed" {
			return err
		}
		reply, err = c.lastReply(ctx, q, turnID)
		return err
	})
	if err != nil {
		c.d.Log.Warn("讀不到回合或它的回覆：遲到的回覆這一次寫不回去，下一輪對帳再找", "assignment", a.ID, "turn", turnID, "error", err)
		return
	}
	if reply == nil || strings.TrimSpace(*reply) == "" {
		return
	}
	var moved, pushed bool
	err = c.d.Store.Write(ctx, func(q db.CoreConn) error {
		now := db.Now()
		var hadResult sql.NullString
		var status string
		var expectsReview int64
		if err := scanOne(ctx, q, selectLateReplyRow, []any{a.ID}, &hadResult, &status, &expectsReview); err != nil {
			return err
		}
		n, err := execRows(ctx, q, writeLateReply, *reply, now, a.ID)
		if err != nil {
			return err
		}
		moved = n > 0
		if !moved || (hadResult.Valid && strings.TrimSpace(hadResult.String) != "") {
			return nil
		}
		noticed := expectsReview == 0 && status == "completed"
		kind := "assignment_completed"
		if noticed {
			kind = "assignment_noticed"
		}
		payload, err := marshalJSON(map[string]any{
			"bot_id": a.TargetBotID, "turn_status": "completed", "evidence_complete": true,
			"result": *reply, "error": nil, "needs_review": !noticed, "late_reply": true,
			"assignment_status": status, "note": lateReplyNote,
		})
		if err != nil {
			return err
		}
		n, err = execRows(ctx, q, insertLateReplyEvent, db.NewULID(), store.SupervisorID,
			fmt.Sprintf("assignment_late_reply:%s:%s", a.ID, turnID), a.ID, a.TargetBotID, turnID, kind, payload, now, now)
		pushed = n > 0
		return err
	})
	if err != nil {
		c.d.Log.Warn("could not write a late reply back to its assignment", "assignment", a.ID, "error", err)
		return
	}
	if !moved {
		return
	}
	c.d.Log.Info("late hook reply written back to its assignment", "assignment", a.ID, "turn", turnID, "pushed", pushed)
	c.emit("supervisor_changed", map[string]any{"assignment_id": a.ID, "status": a.Status})
	tid := turnID
	c.shadowSettled(ctx, a.ID, a.TargetBotID, &tid, "completed", reply)
}

func execRows(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (c *Controller) OnTurnDone(ctx context.Context, turnID, status string) {
	if status != "completed" && status != "completed_fallback" && status != "failed" {
		return
	}
	if err := c.settleFinishedTurn(ctx, turnID, status); err != nil {
		c.d.Log.Warn("回合結束了，結案要的東西卻讀不到（或寫不進去）：這一次不結案，下一輪對帳再試", "turn", turnID, "error", err)
	}
}

func (c *Controller) settleFinishedTurn(ctx context.Context, turnID, status string) error {
	var a *store.Assignment
	var turnError, reply *string
	if err := c.d.Store.Read(func(q db.CoreConn) error {
		var err error
		a, err = supervisorinbox.AssignmentByTurn(ctx, q, turnID)
		return err
	}); err != nil {
		return err
	}
	if a == nil || !a.IsExecuting() {
		return nil
	}
	if err := c.d.Store.Read(func(q db.CoreConn) error {
		var err error
		turnError, err = turnErrorOf(ctx, q, turnID)
		return err
	}); err != nil {
		return err
	}
	if turnError != nil {
		if err := store.SetTurnError(ctx, c.d.Store, a.ID, *turnError); err != nil {
			return err
		}
	}
	if err := c.d.Store.Read(func(q db.CoreConn) error {
		var err error
		reply, err = c.lastReply(ctx, q, turnID)
		return err
	}); err != nil {
		return err
	}
	end := TurnEnd{Status: status, Reply: reply, TurnError: turnError}
	if end.CutByLimit() {
		b, err := c.bot(ctx, a.TargetBotID)
		if err != nil {
			return err
		}
		if b != nil {
			hit, err := c.d.Quota.TryLimitHitForBot(ctx, b.ID)
			if err != nil {
				return err
			}
			if hit != nil {
				c.parkQuota(ctx, *a, *hit, "turn")
				return nil
			}
		}
	}
	ok := status == "completed" || status == "completed_fallback"
	var errMsg *string
	if !ok {
		s := status
		errMsg = &s
	}
	c.settle(ctx, *a, status, status != "completed_fallback", reply, errMsg)
	return nil
}

func turnErrorOf(ctx context.Context, q db.CoreConn, turnID string) (*string, error) {
	v, err := optionalString(ctx, q, selectTurnError, turnID)
	if err != nil || v == nil || strings.TrimSpace(*v) == "" {
		return nil, err
	}
	return v, nil
}

func (c *Controller) readFailed(ctx context.Context, sweep string, err error) {
	if ctx.Err() == nil {
		c.d.Log.Warn("supervisor sweep could not read its rows; this round is skipped", "sweep", sweep, "error", err)
	}
}

func (c *Controller) Reconcile(ctx context.Context) {
	open, err := store.OpenAssignments(ctx, c.d.Store)
	if err != nil {
		c.readFailed(ctx, "reconcile open assignments", err)
		return
	}
	for _, a := range open {
		if ctx.Err() != nil {
			return
		}
		if a.TurnID == nil {
			continue
		}
		turnID := *a.TurnID
		var turn *db.Turn
		if err := c.d.Store.Read(func(q db.CoreConn) error {
			var err error
			turn, err = db.Fetch[db.Turn](ctx, q, turnID)
			return err
		}); err != nil {
			c.readFailed(ctx, "reconcile turn "+turnID, err)
			continue
		}
		if turn == nil {
			why := "turn no longer exists"
			c.settle(ctx, a, "turn_missing", false, nil, &why)
			continue
		}
		if turn.Status != "in_flight" && turn.Status != "queued" {
			c.OnTurnDone(ctx, turnID, turn.Status)
		}
	}
	c.sweepMissingEvents(ctx)
	c.sweepLateReplies(ctx)
}

func (c *Controller) sweepLateReplies(ctx context.Context) {
	stmt := strings.Replace(selectLateReplies, "SELECT a.*", "SELECT "+prefixedColumns("a."), 1)
	var rows []store.Assignment
	if err := c.d.Store.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, stmt, store.SupervisorID)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			a, err := supervisorinbox.ScanAssignment(r)
			if err != nil {
				return err
			}
			rows = append(rows, a)
		}
		return r.Err()
	}); err != nil {
		c.readFailed(ctx, "late replies", err)
		return
	}
	for _, a := range rows {
		if a.TurnID != nil {
			c.lateReply(ctx, a, *a.TurnID)
		}
	}
}

func prefixedColumns(prefix string) string {
	parts := strings.Split(supervisorinbox.AssignmentColumns, ", ")
	for i, p := range parts {
		parts[i] = prefix + p
	}
	return strings.Join(parts, ", ")
}

func (c *Controller) sweepMissingEvents(ctx context.Context) {
	orphans, err := store.SettledWithoutEvent(ctx, c.d.Store, 50)
	if err != nil {
		c.readFailed(ctx, "settled assignments without an event", err)
		return
	}
	for _, a := range orphans {
		ok := a.TurnStatus != nil && (*a.TurnStatus == "completed" || *a.TurnStatus == "completed_fallback")
		kind := "assignment_failed"
		if ok {
			kind = "assignment_completed"
		}
		var evidence any
		if a.EvidenceComplete != nil {
			evidence = *a.EvidenceComplete != 0
		}
		payload := map[string]any{
			"bot_id": a.TargetBotID, "turn_status": optAny(a.TurnStatus), "evidence_complete": evidence,
			"result": optAny(a.Result), "error": optAny(a.Error), "needs_review": true, "recovered": true,
		}
		id, bot := a.ID, a.TargetBotID
		if _, inserted, err := supervisorinbox.PushInbox(ctx, c.d.Store, eventKey(kind, a), kind, &id, &bot, a.TurnID, payload); err == nil && inserted {
			c.d.Log.Warn("recovered an assignment result that was never queued for the manager", "assignment", a.ID)
		}
	}
}
