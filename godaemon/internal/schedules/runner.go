package schedules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	lcq "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const TickEvery = 20 * time.Second

type Runner struct {
	store *db.CoreStore
	host  Host
}

func NewRunner(store *db.CoreStore, host Host) *Runner {
	return &Runner{store: store, host: host}
}

type windowState int

const (
	windowClear windowState = iota
	windowHeld
	windowUnreadable
)

func (r *Runner) window(ctx context.Context) windowState {
	held, unreadable, err := r.host.Maintenance().WindowHeld(ctx)
	switch {
	case err != nil || unreadable != nil:
		return windowUnreadable
	case held != nil:
		return windowHeld
	}
	return windowClear
}

func (r *Runner) lock(ctx context.Context, botID string) (func(), error) {
	g, err := r.host.BotLock().LockBot(ctx, ports.BotID(botID))
	if err != nil {
		return nil, err
	}
	return sync.OnceFunc(g.Unlock), nil
}

func (r *Runner) tryLock(botID string) (func(), bool) {
	g, ok := r.host.BotLock().TryLockBot(ports.BotID(botID))
	if !ok {
		return nil, false
	}
	return sync.OnceFunc(g.Unlock), true
}

func (r *Runner) read(fn func(q db.CoreConn) error) error {
	return r.store.Read(fn)
}

const botsToStartSQL = `SELECT o.bot_id FROM schedule_occurrences o JOIN turns t ON t.id = o.turn_id WHERE o.status = 'queued' AND t.status = 'queued' AND t.awaits_start = 1
	UNION
	SELECT o.bot_id FROM schedule_occurrences o JOIN schedules s ON s.id = o.schedule_id JOIN conversations c ON c.bot_id = o.bot_id JOIN turns t ON t.conversation_id = c.id AND t.status = 'queued'
	 WHERE o.status = 'pending' AND o.waiting_reason = 'bot_busy' AND (o.next_retry_at IS NULL OR o.next_retry_at <= ?)
	   AND s.enabled = 1 AND s.deleted_at IS NULL AND s.generation = o.generation
	 GROUP BY o.id, o.bot_id HAVING MIN(t.awaits_start) = 1`

func (r *Runner) Tick(ctx context.Context) error {
	now := db.Now()
	var due []Schedule
	if err := r.read(func(q db.CoreConn) error {
		var err error
		due, err = querySchedules(ctx, q, "WHERE enabled = 1 AND deleted_at IS NULL AND next_due IS NOT NULL AND next_due <= ? ORDER BY next_due, id", now)
		return err
	}); err != nil {
		return err
	}
	for _, s := range due {
		if err := r.Materialize(ctx, s, now); err != nil {
			slog.Warn("schedule materialize failed", "schedule", s.ID, "error", err)
		}
	}
	if err := r.expireQueuedRetries(ctx, now); err != nil {
		return err
	}
	settled, err := Settle(ctx, r.store, now, r.host.OutcomeModel())
	for _, t := range settled {
		r.notifyTransition(ctx, t)
		if ShouldClearAfter(t) {
			r.spawnClearAfter(t.BotID)
		}
	}
	if err != nil {
		return err
	}
	var open []Occurrence
	if err := r.read(func(q db.CoreConn) error {
		var err error
		open, err = OpenOccurrences(ctx, q)
		return err
	}); err != nil {
		return err
	}
	for _, occ := range open {
		if occ.Status != "pending" {
			continue
		}
		if _, err := r.enqueue(ctx, occ.ID, false); err != nil {
			slog.Warn("schedule enqueue failed; ledger keeps it pending", "occurrence", occ.ID, "error", err)
		}
	}
	var bots []string
	if err := r.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, botsToStartSQL, db.Now())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			bots = append(bots, id)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	for _, botID := range bots {
		if r.window(ctx) != windowClear {
			continue
		}
		var run *db.Run
		if err := r.read(func(q db.CoreConn) error {
			var err error
			run, err = db.ActiveRun(ctx, q, botID)
			return err
		}); err != nil {
			return err
		}
		if run == nil {
			r.host.KickPaced(botID)
		}
	}
	return nil
}

func (r *Runner) expireQueuedRetries(ctx context.Context, now string) error {
	var heads []Occurrence
	if err := r.read(func(q db.CoreConn) error {
		var err error
		heads, err = OpenOccurrences(ctx, q)
		return err
	}); err != nil {
		return err
	}
	for _, head := range heads {
		if head.Status != "queued" || head.AttemptNo <= 1 {
			continue
		}
		if err := r.expireOne(ctx, head.ID, head.BotID, now); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) expireOne(ctx context.Context, occID, botID, now string) error {
	unlock, ok := r.tryLock(botID)
	if !ok {
		return nil
	}
	defer unlock()
	var (
		rv      *lcq.Revoked
		turn    string
		why     string
		sched   Schedule
		occ     Occurrence
		expired bool
	)
	err := r.store.Write(ctx, func(q db.CoreConn) error {
		o, err := GetOccurrence(ctx, q, occID)
		if err != nil || o == nil || o.Status != "queued" || o.AttemptNo <= 1 {
			return err
		}
		s, err := GetSchedule(ctx, q, o.ScheduleID)
		if err != nil || s == nil {
			return err
		}
		due, ok := rstime.ParseRFC3339(o.ScheduledFor)
		if !ok {
			return fmt.Errorf("scheduled_for 不是 RFC3339：%s", o.ScheduledFor)
		}
		deadline := due.Add(minutes(s.RetryDeadlineMins))
		budgetRemoved := o.AttemptNo > s.RetryCount+1
		if nowT, ok := rstime.ParseRFC3339(now); ok && !budgetRemoved && nowT.Compare(deadline) <= 0 {
			return nil
		}
		if o.TurnID == nil {
			return nil
		}
		reason := "失敗重試已超過截止時間，尚未送出的排隊已撤回"
		if budgetRemoved {
			reason = "失敗重試次數已縮減，尚未送出的排隊已撤回"
		}
		got, err := lcq.RevokeQueuedTurnTx(ctx, q, *o.TurnID, reason)
		if err != nil || got == nil {
			return err
		}
		if err := FinishOpen(ctx, q, o.ID, "failed", reason, now); err != nil {
			return err
		}
		rv, turn, why, sched, occ, expired = got, *o.TurnID, reason, *s, *o, true
		return nil
	})
	unlock()
	if err != nil || !expired {
		return err
	}
	r.host.AnnounceRevoked(ctx, turn, *rv)
	r.notifyTerminal(ctx, sched, occ.ID, "failed", &why, occ.AttemptNo, occ.Source == "dry_run")
	return nil
}

func ShouldClearAfter(t Transition) bool {
	return t.ClearAfter && t.Status == "done" && t.Outcome == "success"
}

func (r *Runner) spawnClearAfter(botID string) {
	r.host.Spawn("clear-after-done", func(ctx context.Context) {
		if _, err := r.ClearBotAfter(ctx, botID); err != nil {
			slog.Warn("clear-after-done restart failed", "bot", botID, "error", err)
		}
	})
}

func (r *Runner) ClearBotAfter(ctx context.Context, botID string) (string, error) {
	var run *db.Run
	var open int64
	if err := r.read(func(q db.CoreConn) error {
		var err error
		if run, err = db.ActiveRun(ctx, q, botID); err != nil || run == nil {
			return err
		}
		return scanCount(ctx, q, &open, `SELECT (SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id = t.conversation_id
			WHERE c.bot_id = ? AND t.status IN ('queued','in_flight'))
			+ (SELECT COUNT(*) FROM schedule_occurrences WHERE bot_id = ? AND status IN ('pending','queued'))`, botID, botID)
	}); err != nil {
		return "", err
	}
	if run == nil || open > 0 || r.window(ctx) != windowClear {
		return "", nil
	}
	runID, err := r.host.RestartIdle(ctx, botID)
	if err != nil {
		return "", err
	}
	slog.Info("schedule cleared the bot conversation after done", "bot", botID, "run", runID)
	return runID, nil
}

func scanCount(ctx context.Context, q db.CoreConn, dst *int64, query string, args ...any) error {
	found, err := scanOne(ctx, q, query, args, dst)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("count 沒有回傳列")
	}
	return nil
}

func (r *Runner) notifyTransition(ctx context.Context, t Transition) {
	r.host.Emit(ctx, "schedules_changed", map[string]any{"project_id": t.ProjectID, "id": t.ScheduleID})
	if WantsNotice(t.Notify, t.Outcome) {
		r.host.Emit(ctx, "schedule_notice", map[string]any{
			"project_id": t.ProjectID, "schedule_id": t.ScheduleID, "schedule_code": t.ScheduleCode,
			"schedule_name": t.ScheduleName, "occurrence_id": t.OccurrenceID, "status": t.Status,
			"outcome": t.Outcome, "attempt_no": t.AttemptNo, "error": t.Error,
		})
		r.host.PushNotice(ctx, t)
	}
}

func (r *Runner) notifyTerminal(ctx context.Context, s Schedule, occID, status string, errMsg *string, attempt int64, dryRun bool) {
	outcome := "unknown"
	if status == "failed" {
		outcome = "failed"
	}
	notify := s.Notify
	if dryRun {
		notify = "none"
	}
	r.notifyTransition(ctx, Transition{
		ScheduleID: s.ID, ScheduleName: s.Name, ScheduleCode: s.Code(), ProjectID: s.ProjectID,
		OccurrenceID: occID, Status: status, Notify: notify, Error: errMsg, BotID: s.BotID,
		ClearAfter: s.ClearAfter == 1, Outcome: outcome, AttemptNo: attempt,
	})
}

func (r *Runner) Materialize(ctx context.Context, s Schedule, now string) error {
	if s.NextDue == nil {
		return nil
	}
	due := *s.NextDue
	var spec schedcore.Spec
	if err := serdejson.UnmarshalStringWithOptions(s.SpecJSON, &spec, specOpts); err != nil {
		return fmt.Errorf("spec_json：%w", err)
	}
	nowT, ok := rstime.ParseRFC3339(now)
	if !ok {
		return fmt.Errorf("now 不是 RFC3339：%s", now)
	}
	dueT, ok := rstime.ParseRFC3339(due)
	if !ok {
		return fmt.Errorf("next_due 不是 RFC3339：%s", due)
	}
	afterDue := dueT.Instant.Add(time.Millisecond)
	slot, found, err := schedcore.SlotAt(spec, s.TZ, dueT.Instant)
	if err != nil {
		return err
	}
	floor := afterDue
	if found {
		floor = maxTime(floor, slot.End.Add(time.Millisecond))
	}
	hit, nextOK, err := schedcore.NextExcludingDone(spec, s.TZ, maxTime(nowT.Instant, floor), parseDayDone(s.DayDone), nil)
	if err != nil {
		return err
	}
	next := hit.When
	var nextStr *string
	if nextOK {
		v := rstime.Time{Instant: next}.ISOMillis()
		nextStr = &v
	}
	var slotLabel *string
	if found && slot.Label != "" {
		l := slot.Label
		slotLabel = &l
	}
	return r.store.Write(ctx, func(q db.CoreConn) error {
		cur, err := GetSchedule(ctx, q, s.ID)
		if err != nil || cur == nil {
			return err
		}
		if cur.Enabled != 1 || cur.DeletedAt != nil || cur.NextDue == nil || *cur.NextDue != due || cur.Generation != s.Generation {
			return nil
		}
		open, err := OpenOccurrence(ctx, q, s.ID)
		if err != nil {
			return err
		}
		switch {
		case open != nil && open.Source == "dry_run":
			return nil
		case open != nil:
			if err := MergeIntoOpen(ctx, q, open.ID, now); err != nil {
				return err
			}
		default:
			occ := &Occurrence{
				ID: db.NewULID(), ScheduleID: s.ID, Source: "scheduled", ScheduledFor: due, Generation: s.Generation,
				BotID: s.BotID, Prompt: s.Prompt, SlotLabel: slotLabel, Status: "pending", CreatedAt: now, UpdatedAt: now,
			}
			if err := InsertOccurrence(ctx, q, occ); err != nil {
				return err
			}
		}
		return SetNextDue(ctx, q, s.ID, nextStr, now)
	})
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (r *Runner) Enqueue(ctx context.Context, occID string) (bool, error) {
	return r.enqueue(ctx, occID, true)
}

func (r *Runner) enqueue(ctx context.Context, occID string, wait bool) (bool, error) {
	var head *Occurrence
	var sched *Schedule
	if err := r.read(func(q db.CoreConn) error {
		var err error
		if head, err = GetOccurrence(ctx, q, occID); err != nil || head == nil {
			return err
		}
		sched, err = GetSchedule(ctx, q, head.ScheduleID)
		return err
	}); err != nil {
		return false, err
	}
	if head != nil && head.Status == "pending" && (head.NextRetryAt == nil || tsCmp(*head.NextRetryAt, db.Now()) <= 0) &&
		sched != nil && sched.FromBase == 1 && sched.Enabled == 1 && sched.DeletedAt == nil && sched.Generation == head.Generation {
		r.host.Dispatch(ctx, occID)
		return false, nil
	}
	return r.enqueueNow(ctx, occID, wait)
}

type enqueueOutcome int

const (
	enqueueSkipped enqueueOutcome = iota
	enqueueStopped
	enqueueBound
)

func (r *Runner) EnqueueNow(ctx context.Context, occID string) (bool, error) {
	return r.enqueueNow(ctx, occID, true)
}

func (r *Runner) enqueueNow(ctx context.Context, occID string, wait bool) (bool, error) {
	var head *Occurrence
	if err := r.read(func(q db.CoreConn) error {
		var err error
		head, err = GetOccurrence(ctx, q, occID)
		return err
	}); err != nil {
		return false, err
	}
	if head == nil || head.Status != "pending" {
		return false, nil
	}
	if head.NextRetryAt != nil && tsCmp(*head.NextRetryAt, db.Now()) > 0 {
		return false, nil
	}
	botID := head.BotID
	var unlock func()
	if wait {
		var err error
		if unlock, err = r.lock(ctx, botID); err != nil {
			return false, err
		}
	} else {
		var ok bool
		if unlock, ok = r.tryLock(botID); !ok {
			r.setWaitFor(ctx, occID, "bot_busy", db.Now())
			return false, nil
		}
	}
	defer unlock()
	now := db.Now()
	conv, err := db.EnsureConversationID(ctx, r.store, botID)
	if err != nil {
		unlock()
		return false, err
	}
	var run *db.Run
	var queuedAhead int64
	if err := r.read(func(q db.CoreConn) error {
		var err error
		if run, err = db.ActiveRun(ctx, q, botID); err != nil {
			return err
		}
		return scanCount(ctx, q, &queuedAhead, "SELECT COUNT(*) FROM turns WHERE conversation_id = ? AND status = 'queued'", conv)
	}); err != nil {
		unlock()
		return false, err
	}
	switch r.window(ctx) {
	case windowHeld:
		r.setWaitFor(ctx, occID, "maintenance_window", now)
		return false, nil
	case windowUnreadable:
		r.setWaitFor(ctx, occID, "maintenance_unreadable", now)
		return false, nil
	case windowClear:
	}
	var res enqueueResult
	err = r.store.Write(ctx, func(q db.CoreConn) error {
		occ, err := GetOccurrence(ctx, q, occID)
		if err != nil {
			return err
		}
		if occ == nil || occ.Status != "pending" {
			return nil
		}
		sched, err := GetSchedule(ctx, q, occ.ScheduleID)
		if err != nil {
			return err
		}
		if sched == nil || sched.Enabled != 1 || sched.DeletedAt != nil || sched.Generation != occ.Generation {
			res.outcome = enqueueStopped
			return FinishOpen(ctx, q, occID, "cancelled", "排程已停用、刪除或已修改", now)
		}
		res.occ, res.sched = *occ, *sched
		if occ.NextRetryAt != nil {
			if occ.AttemptNo > sched.RetryCount+1 {
				res.schedMoved = true
				res.outcome = enqueueStopped
				return FinishOpen(ctx, q, occID, "failed", "失敗重試次數已縮減", now)
			}
			due, ok := rstime.ParseRFC3339(occ.ScheduledFor)
			if !ok {
				return fmt.Errorf("scheduled_for 不是 RFC3339：%s", occ.ScheduledFor)
			}
			nowT, ok := rstime.ParseRFC3339(now)
			if !ok {
				return fmt.Errorf("now 不是 RFC3339：%s", now)
			}
			if nowT.Compare(due.Add(minutes(sched.RetryDeadlineMins))) > 0 {
				res.schedMoved = true
				res.outcome = enqueueStopped
				return FinishOpen(ctx, q, occID, "failed", "失敗重試已超過截止時間", now)
			}
			if tsCmp(*occ.NextRetryAt, now) > 0 {
				return nil
			}
		}
		kind, ok, err := EligibleBotTx(ctx, q, occ.BotID, &sched.ProjectID)
		if err != nil {
			return err
		}
		if !ok {
			res.unavail = true
			res.outcome = enqueueStopped
			res.changed, err = setBotUnavailable(ctx, q, occID, now)
			return err
		}
		when, ok := rstime.ParseRFC3339(occ.ScheduledFor)
		if !ok {
			return fmt.Errorf("scheduled_for 不是 RFC3339：%s", occ.ScheduledFor)
		}
		slot := ""
		if occ.SlotLabel != nil {
			slot = *occ.SlotLabel
		}
		prompt := schedcore.Expand(occ.Prompt, schedcore.NewCtx(loadLocation(sched.TZ), when.Instant, sched.Name, slot))
		text, empty := r.host.PaneText(kind, prompt)
		if empty {
			res.emptyText = true
			res.outcome = enqueueStopped
			return FinishOpen(ctx, q, occID, "failed", "排程的 prompt 清理後是空的", now)
		}
		res.kind = kind
		wait := func(reason string) error {
			res.waitReason = reason
			res.outcome = enqueueStopped
			var err error
			res.changed, err = SetWaitingReason(ctx, q, occID, &reason, now)
			return err
		}
		if sched.FromBase == 1 {
			snap, err := GetSnapshot(ctx, q, occ.BotID)
			if err != nil {
				return err
			}
			if run == nil || !matchesFork(occ.RunnerJSON, run.ID, snap) {
				return nil
			}
		}
		if run != nil && run.State == "stopping" {
			return wait("stopping")
		}
		if queuedAhead > 0 {
			return wait("bot_busy")
		}
		awaitsStart := int64(0)
		if run == nil || run.State == "starting" {
			awaitsStart = 1
		}
		var full *turnctl.UserQueueFull
		if err := turnctl.AdmitQueued(ctx, q, conv, ports.QueueClassUser); errors.As(err, &full) {
			return wait("bot_busy")
		} else if err != nil {
			return err
		}
		turnID, msgID := db.NewULID(), db.NewULID()
		if _, err := q.ExecContext(ctx, `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at, prompt_text, awaits_idle, awaits_start)
			VALUES (?,?,NULL,'web','queued','pending',NULL,?,?,1,?)`, turnID, conv, now, text, awaitsStart); err != nil {
			return fmt.Errorf("insert scheduled turn：%w", err)
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, relay_unverified, created_at)
			VALUES (?,?,?,'user',?,'web','daemon',0,?)`, msgID, conv, turnID, prompt, now); err != nil {
			return fmt.Errorf("insert scheduled message：%w", err)
		}
		if err := MarkStarted(ctx, q, occID, now); err != nil {
			return err
		}
		if err := BindQueued(ctx, q, occID, conv, turnID, now); err != nil {
			return err
		}
		res.turnID, res.msgID, res.outcome = turnID, msgID, enqueueBound
		return nil
	})
	unlock()
	if err != nil {
		return false, err
	}
	return r.finishEnqueue(ctx, occID, botID, run == nil, wait, res), nil
}

type enqueueResult struct {
	outcome    enqueueOutcome
	sched      Schedule
	occ        Occurrence
	kind       string
	turnID     string
	msgID      string
	waitReason string
	changed    bool
	emptyText  bool
	unavail    bool
	schedMoved bool
}

func (r *Runner) finishEnqueue(ctx context.Context, occID, botID string, noRun, byUser bool, res enqueueResult) bool {
	now := db.Now()
	dry := res.occ.Source == "dry_run"
	switch {
	case res.unavail:
		if res.changed {
			r.host.Emit(ctx, "schedules_changed", map[string]any{"project_id": res.sched.ProjectID, "id": res.sched.ID})
		}
		if !dry && res.sched.Notify != "none" && IsBotUnavailableOverdue(res.occ.ScheduledFor, res.sched.SpecJSON, res.sched.TZ, now) {
			var reason string
			_ = r.read(func(q db.CoreConn) error {
				reason = BotUnavailableReason(ctx, q, botID, res.sched.ProjectID)
				return nil
			})
			r.host.PushBotUnavailable(ctx, res.sched, occID, reason)
		}
		return false
	case res.emptyText:
		msg := "prompt 是空的"
		r.notifyTerminal(ctx, res.sched, occID, "failed", &msg, res.occ.AttemptNo, dry)
		return false
	case res.schedMoved:
		r.host.Emit(ctx, "schedules_changed", map[string]any{"project_id": res.sched.ProjectID, "id": res.sched.ID})
		return false
	case res.waitReason != "":
		if res.changed {
			r.host.Emit(ctx, "schedules_changed", map[string]any{"project_id": res.sched.ProjectID, "id": res.sched.ID})
		}
		return false
	case res.outcome == enqueueBound:
		r.host.PublishPrompt(ctx, botID, res.msgID)
		r.host.EmitTurn(ctx, res.turnID)
		r.host.Emit(ctx, "schedules_changed", map[string]any{"project_id": res.sched.ProjectID, "id": res.sched.ID})
		switch {
		case noRun && byUser:
			r.host.Kick(botID)
		case noRun:
			r.host.KickPaced(botID)
		}
		r.host.ScheduleFlush(botID)
		return true
	}
	return false
}

func setBotUnavailable(ctx context.Context, q db.CoreConn, occID, now string) (bool, error) {
	res, err := q.ExecContext(ctx, "UPDATE schedule_occurrences SET waiting_reason = 'bot_unavailable', updated_at = ? WHERE id = ? AND status = 'pending' AND waiting_reason IS NOT 'bot_unavailable'", now, occID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *Runner) setWaitFor(ctx context.Context, occID, reason, now string) {
	var occ *Occurrence
	var sched *Schedule
	if err := r.read(func(q db.CoreConn) error {
		var err error
		if occ, err = GetOccurrence(ctx, q, occID); err != nil || occ == nil {
			return err
		}
		sched, err = GetSchedule(ctx, q, occ.ScheduleID)
		return err
	}); err != nil || sched == nil {
		return
	}
	r.setWait(ctx, *sched, occID, reason, now)
}

func (r *Runner) setWait(ctx context.Context, sched Schedule, occID, reason, now string) {
	var changed bool
	err := r.store.Write(ctx, func(q db.CoreConn) error {
		var err error
		changed, err = SetWaitingReason(ctx, q, occID, &reason, now)
		return err
	})
	if err != nil {
		slog.Warn("set waiting reason failed", "occurrence", occID, "error", err)
		return
	}
	if changed {
		r.host.Emit(ctx, "schedules_changed", map[string]any{"project_id": sched.ProjectID, "id": sched.ID})
	}
}

type Withdrawn struct {
	TurnID  string
	Revoked lcq.Revoked
}

func WithdrawOpenTx(ctx context.Context, q db.CoreConn, scheduleID, why, now string) (*Withdrawn, error) {
	if _, err := q.ExecContext(ctx, "UPDATE schedule_occurrences SET status = 'cancelled', error = ?, waiting_reason = NULL, updated_at = ? WHERE schedule_id = ? AND status = 'pending'", why, now, scheduleID); err != nil {
		return nil, err
	}
	var turn *string
	found, err := scanOne(ctx, q, "SELECT turn_id FROM schedule_occurrences WHERE schedule_id = ? AND status = 'queued' LIMIT 1", []any{scheduleID}, &turn)
	if err != nil || !found || turn == nil {
		return nil, err
	}
	rv, err := lcq.RevokeQueuedTurnTx(ctx, q, *turn, why)
	if err != nil || rv == nil {
		return nil, err
	}
	if _, err := q.ExecContext(ctx, "UPDATE schedule_occurrences SET status = 'cancelled', error = ?, updated_at = ? WHERE turn_id = ? AND status = 'queued'", why, now, *turn); err != nil {
		return nil, err
	}
	return &Withdrawn{TurnID: *turn, Revoked: *rv}, nil
}

const eligibleBotSQL = `SELECT b.kind, b.project_id FROM bots b JOIN projects p ON p.id = b.project_id
	WHERE b.id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL
	AND b.managed_by = 'user' AND b.parent_bot_id IS NULL
	AND NOT EXISTS (SELECT 1 FROM bot_shares s WHERE s.bot_id = b.id)
	AND NOT EXISTS (SELECT 1 FROM shared_bots s WHERE s.bot_id = b.id AND s.profile = 'restricted')`

func EligibleBotTx(ctx context.Context, q db.CoreConn, botID string, projectID *string) (string, bool, error) {
	var kind, project string
	found, err := scanOne(ctx, q, eligibleBotSQL, []any{botID}, &kind, &project)
	if err != nil || !found {
		return "", false, err
	}
	if projectID != nil && *projectID != project {
		return "", false, nil
	}
	return kind, true, nil
}

func IsBotUnavailableOverdue(scheduledFor, specJSON, tz, now string) bool {
	sched, ok := rstime.ParseRFC3339(scheduledFor)
	if !ok {
		return false
	}
	nowT, ok := rstime.ParseRFC3339(now)
	if !ok {
		return false
	}
	limit := sched.Instant.Add(5 * time.Minute)
	var spec schedcore.Spec
	if err := serdejson.UnmarshalStringWithOptions(specJSON, &spec, specOpts); err == nil {
		if hit, found, err := schedcore.SlotAt(spec, tz, sched.Instant); err == nil && found {
			limit = maxTime(limit, hit.End)
		}
	}
	return nowT.Instant.Compare(limit) >= 0
}

func BotUnavailableReason(ctx context.Context, q db.CoreConn, botID, projectID string) string {
	var deleted, botProject, managedBy, parent *string
	found, err := scanOne(ctx, q, "SELECT deleted_at, project_id, managed_by, parent_bot_id FROM bots WHERE id = ?", []any{botID}, &deleted, &botProject, &managedBy, &parent)
	switch {
	case err != nil || !found:
		return "bot 不存在"
	case deleted != nil:
		return "bot 已刪除"
	case botProject == nil || *botProject != projectID:
		return "bot 已換專案"
	case parent != nil:
		return "bot 為子代理"
	case managedBy == nil || *managedBy != "user":
		return "bot 非使用者管理"
	}
	var pDeleted, handedOff *string
	found, err = scanOne(ctx, q, "SELECT deleted_at, handed_off_to FROM projects WHERE id = ?", []any{projectID}, &pDeleted, &handedOff)
	switch {
	case err != nil || !found:
		return "專案不存在"
	case pDeleted != nil:
		return "專案已刪除"
	case handedOff != nil:
		return "專案已移交"
	}
	var restricted int64
	if err := scanCount(ctx, q, &restricted, `SELECT EXISTS(SELECT 1 FROM bot_shares WHERE bot_id = ? UNION SELECT 1 FROM shared_bots WHERE bot_id = ? AND profile = 'restricted')`, botID, botID); err == nil && restricted == 1 {
		return "bot 屬性受限或已分享"
	}
	return "bot 不符合執行資格"
}

func loadLocation(tz string) *time.Location {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

var specOpts = serdejson.UnmarshalOptions{DefaultMissingFields: true}

func tsCmp(a, b string) int {
	x, okA := rstime.ParseRFC3339(a)
	y, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return x.Compare(y)
	}
	return strings.Compare(a, b)
}
