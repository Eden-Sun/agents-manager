package controller

import (
	"context"
	"errors"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const unreadableRetrySecs int64 = 10

func pauseNote(until string) string {
	return "restart window held until " + until
}

func (c *Controller) assignment(ctx context.Context, id string) (*store.Assignment, error) {
	var a *store.Assignment
	err := c.d.Store.Read(func(q db.CoreConn) error {
		var err error
		a, err = supervisorinbox.AssignmentByID(ctx, q, id)
		return err
	})
	return a, err
}

func (c *Controller) bot(ctx context.Context, id string) (*db.Bot, error) {
	var b *db.Bot
	err := c.d.Store.Read(func(q db.CoreConn) error {
		var err error
		b, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return b, err
}

func (c *Controller) Dispatch(ctx context.Context, assignmentID string) {
	a, err := c.assignment(ctx, assignmentID)
	if err != nil || a == nil || a.Status != "queued" {
		return
	}
	target, err := c.bot(ctx, a.TargetBotID)
	if err != nil {
		_ = store.Defer(ctx, c.d.Store, a.ID, c.isoIn(30), "db: "+err.Error())
		return
	}
	if target == nil || target.DeletedAt != nil {
		c.dispatchFailed(ctx, *a, "target bot no longer exists")
		return
	}
	role, err := store.RoleOfBot(ctx, c.d.Store, a.TargetBotID)
	if err != nil {
		until := c.isoIn(unreadableRetrySecs)
		_ = store.Hold(ctx, c.d.Store, a.ID, until, "cannot tell whether the target is an AGM role: "+err.Error())
		c.d.Log.Warn("assignment held: target role membership cannot be read", "assignment", a.ID, "bot", a.TargetBotID, "until", until, "error", err)
		return
	}
	if role != nil {
		c.dispatchFailed(ctx, *a, "target bot is now an AGM role; hand it over through the role queue instead")
		return
	}
	hit, err := c.d.Quota.TryLimitHitForBot(ctx, target.ID)
	if err != nil {
		until := c.isoIn(unreadableRetrySecs)
		_ = store.Hold(ctx, c.d.Store, a.ID, until, "cannot tell whether the target's identity has hit its limit: "+err.Error())
		c.d.Log.Warn("assignment held: cannot tell whether its target has hit its limit", "assignment", a.ID, "until", until, "error", err)
		return
	}
	if hit != nil {
		c.parkQuota(ctx, *a, *hit, "dispatch")
		return
	}
	held, unreadable, err := c.d.Maint.WindowHeld(ctx)
	switch {
	case err != nil || unreadable != nil:
		until := c.isoIn(unreadableRetrySecs)
		_ = store.Hold(ctx, c.d.Store, a.ID, until, "restart window state unreadable; retrying (fail closed)")
		c.d.Log.Warn("assignment held: the restart window state cannot be read", "assignment", a.ID, "until", until)
		return
	case held != nil:
		until := held.ExpiresAt
		_ = store.Hold(ctx, c.d.Store, a.ID, until, pauseNote(until))
		c.d.Log.Info("assignment held: a restart window is open", "assignment", a.ID, "until", until, "holder", held.Owner)
		return
	}

	var responder *string
	if a.ReviewRole == nil || *a.ReviewRole != "patrol" {
		responder, err = c.responderBot(ctx)
		if err != nil {
			until := c.isoIn(unreadableRetrySecs)
			_ = store.Hold(ctx, c.d.Store, a.ID, until, "cannot read responder attribution: "+err.Error())
			c.d.Log.Warn("assignment held: responder attribution cannot be read", "assignment", a.ID, "until", until, "error", err)
			return
		}
	}
	sup, err := store.GetOrInit(ctx, c.d.Store)
	if err != nil {
		_ = store.Defer(ctx, c.d.Store, a.ID, c.isoIn(30), "could not read the supervisor row: "+err.Error())
		c.d.Log.Warn("holding the assignment: cannot attribute it to the manager", "assignment", a.ID, "error", err)
		return
	}
	from := responder
	if from == nil {
		from = sup.BotID
	}
	if from == nil {
		_ = store.Defer(ctx, c.d.Store, a.ID, c.isoIn(30), "supervisor has no bot id; cannot attribute the assignment")
		c.d.Log.Warn("holding the assignment: the supervisor has no bot to attribute it to", "assignment", a.ID)
		return
	}
	pctx, cancel := context.WithTimeout(ctx, c.d.promptTimeout())
	out, err := c.d.Turns.PromptRelayedQueueable(pctx, a.TargetBotID, a.Text, a.DispatchCRID(), from, ports.QueueClassRelay)
	cancel()
	if err == nil {
		c.delivered(ctx, *a, out)
		return
	}
	c.dispatchError(ctx, *a, err)
}

func (c *Controller) responderBot(ctx context.Context) (*string, error) {
	id, err := store.BotForRole(ctx, c.d.Store, store.RoleResponder)
	if err != nil || id == nil {
		return nil, err
	}
	b, err := c.bot(ctx, *id)
	if err != nil || b == nil || b.DeletedAt != nil {
		return nil, err
	}
	return &b.ID, nil
}

func (c *Controller) delivered(ctx context.Context, a store.Assignment, out ports.PromptOut) {
	if out.Delivery == "failed" {
		c.dispatchFailed(ctx, a, "delivery failed")
		return
	}
	moved, err := store.MarkDelivered(ctx, c.d.Store, a.ID, out.TurnID, out.Delivery)
	switch {
	case err != nil:
		c.d.Log.Warn("could not record the delivery; the next tick re-dispatches with the same request id", "assignment", a.ID, "turn", out.TurnID, "error", err)
		return
	case !moved:
		c.d.Log.Warn("交辦在派送途中已被裁示，不記成送達；送出去的那則訊息留在對話裡", "assignment", a.ID, "turn", out.TurnID)
		return
	}
	if out.Delivery == "queued" {
		c.d.Log.Info("對方回合中：交辦排進佇列，等它回合結束再送", "assignment", a.ID, "bot", a.TargetBotID, "turn", out.TurnID)
		key := fmt.Sprintf("assignment_queued:%s:%s", a.ID, out.TurnID)
		payload := map[string]any{
			"bot_id": a.TargetBotID, "turn_id": out.TurnID, "needs_review": false,
			"message": "對方正在回合中，這一筆排進佇列，等它回合結束就送出",
		}
		id, bot, turn := a.ID, a.TargetBotID, out.TurnID
		_, _, _ = supervisorinbox.PushInbox(ctx, c.d.Store, key, "assignment_queued", &id, &bot, &turn, payload)
	}
	c.emit("supervisor_changed", map[string]any{"assignment_id": a.ID, "status": "delivered"})
}

func (c *Controller) dispatchError(ctx context.Context, a store.Assignment, err error) {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		c.retryUpstream(ctx, a, ports.LcDebug(err))
		return
	}
	switch lc.Kind {
	case ports.LcConflict:
		c.conflicted(ctx, a, lc.Body)
	case ports.LcNotFound:
		c.dispatchFailed(ctx, a, "not found: "+lc.Message)
	case ports.LcBad:
		c.dispatchFailed(ctx, a, lc.Message)
	case ports.LcBadValue, ports.LcUnprocessable:
		c.dispatchFailed(ctx, a, compact(lc.Body))
	case ports.LcUncommitted:
		why := fmt.Sprintf("%s: delivery=%s", strField(lc.Body, "error", "uncommitted"), strField(lc.Body, "delivery", "?"))
		_ = store.Hold(ctx, c.d.Store, a.ID, c.isoIn(uncommittedRecheckSecs), why)
		c.d.Log.Warn("交辦送出去了，結果還沒寫進 DB：等一下用同一個 crid 再問", "assignment", a.ID, "turn", lc.Body["turn_id"], "why", why)
	case ports.LcNotFoundValue, ports.LcForbidden, ports.LcUnavailable, ports.LcUpstream:
		c.retryUpstream(ctx, a, ports.LcDebug(lc))
	default:
		c.retryUpstream(ctx, a, ports.LcDebug(lc))
	}
}

func strField(m map[string]any, k, def string) string {
	if s, ok := m[k].(string); ok {
		return s
	}
	return def
}

func compact(v any) string {
	s, err := marshalJSON(v)
	if err != nil {
		return ""
	}
	return s
}

func (c *Controller) retryUpstream(ctx context.Context, a store.Assignment, why string) {
	if !upstreamRetriesLeft(a.Attempts) {
		c.dispatchFailed(ctx, a, why)
		return
	}
	wait := int64(backoffFor(a.Attempts).Seconds())
	_ = store.Defer(ctx, c.d.Store, a.ID, c.isoIn(wait), why)
}

func (c *Controller) conflicted(ctx context.Context, a store.Assignment, body map[string]any) {
	why := conflictReason(body)
	rounds := a.BusyRounds + 1
	mins := envI64(ConflictGiveUpEnv, conflictGiveUpMins)
	switch {
	case a.ConflictSince != nil && conflictGaveUp(*a.ConflictSince, c.now()):
		since := *a.ConflictSince
		c.undeliverable(ctx, a, since, why, fmt.Sprintf("從 %s 起超過 %d 分鐘一直送不進去", since, mins))
	case rounds >= conflictMaxRounds:
		since := a.CreatedAt
		if a.ConflictSince != nil {
			since = *a.ConflictSince
		}
		c.undeliverable(ctx, a, since, why, fmt.Sprintf("連續 %d 輪都排不進去（上限 %d 輪）", rounds, conflictMaxRounds))
	default:
		_ = store.DeferConflict(ctx, c.d.Store, a.ID, c.isoIn(conflictBackoffSecs(a.BusyRounds)), why)
	}
}

func (c *Controller) undeliverable(ctx context.Context, a store.Assignment, since, why, fuse string) {
	mins := envI64(ConflictGiveUpEnv, conflictGiveUpMins)
	note := fmt.Sprintf("%s（最後一次：%s；連續排不進去 %d 輪、累計派送嘗試 %d 次）", fuse, why, a.BusyRounds+1, a.Attempts)
	payload := map[string]any{
		"assignment_id": a.ID, "target_bot_id": a.TargetBotID, "attempts": a.Attempts,
		"busy_rounds": a.BusyRounds + 1, "max_busy_rounds": conflictMaxRounds,
		"waited_mins": mins, "conflict_since": since, "reason": why, "status": "blocked",
		"hint": UndeliverableHint,
	}
	moved, err := store.MarkUndeliverable(ctx, c.d.Store, a.ID, note, eventKey("assignment_undeliverable", a), payload)
	if err != nil {
		c.d.Log.Warn("could not record an undeliverable assignment; will look again next tick", "assignment", a.ID, "error", err)
		return
	}
	if !moved {
		return
	}
	c.d.Log.Warn("assignment could not be delivered; marked blocked", "assignment", a.ID, "bot", a.TargetBotID, "attempts", a.Attempts, "why", why)
	c.emit("supervisor_changed", map[string]any{"assignment_id": a.ID, "status": "blocked"})
}

func (c *Controller) dispatchFailed(ctx context.Context, a store.Assignment, why string) {
	c.d.Log.Warn("assignment could not be dispatched", "assignment", a.ID, "bot", a.TargetBotID, "why", why)
	c.settle(ctx, a, "dispatch_failed", true, nil, &why)
}
