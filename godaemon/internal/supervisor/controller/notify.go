package controller

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	uncommittedDelivery = "delivery_state_uncommitted"

	handledNotifyAfterFailures = `SELECT EXISTS (
            SELECT 1 FROM supervisor_inbox i JOIN turns t ON t.id=i.notify_turn_id
             WHERE i.supervisor_id=? AND i.state='handled' AND COALESCE(i.claimed_by,i.role)=?
               AND t.status IN ('completed','completed_fallback')
               AND t.rowid > COALESCE((SELECT MAX(rowid) FROM turns WHERE id IN ({ids})), 0)
        )`
)

var errRollback = errors.New("rollback")

func InboxNotifyCRID(prefix string, batch []NotifyBatchRow) string {
	rows := append([]NotifyBatchRow(nil), batch...)
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].ID != rows[j].ID {
			return rows[i].ID < rows[j].ID
		}
		return rows[i].Attempts < rows[j].Attempts
	})
	h := sha256.New()
	var n [8]byte
	for _, r := range rows {
		h.Write([]byte(r.ID))
		h.Write([]byte{0xff})
		binary.LittleEndian.PutUint64(n[:], uint64(r.Attempts))
		h.Write(n[:])
	}
	return prefix + hex.EncodeToString(h.Sum(nil))
}

type NotifyBatchRow struct {
	ID       string
	Attempts int64
}

func wakeReason(events []store.InboxRow) string {
	type count struct {
		kind string
		n    int
	}
	var kinds []count
	for _, e := range events {
		if e.Wake != nil && *e.Wake == 0 {
			continue
		}
		found := false
		for i := range kinds {
			if kinds[i].kind == e.Kind {
				kinds[i].n++
				found = true
				break
			}
		}
		if !found {
			kinds = append(kinds, count{e.Kind, 1})
		}
	}
	parts := make([]string, len(kinds))
	for i, k := range kinds {
		if k.n > 1 {
			parts[i] = fmt.Sprintf("%s×%d", k.kind, k.n)
		} else {
			parts[i] = k.kind
		}
	}
	return strings.Join(parts, ", ")
}

func owedAsUnknown(out ports.PromptOut, err error) (ports.PromptOut, error) {
	var lc *ports.LcError
	if err == nil || !errors.As(err, &lc) || lc.Kind != ports.LcUncommitted || lc.Body["error"] != uncommittedDelivery {
		return out, err
	}
	s := func(k string) string {
		v, _ := lc.Body[k].(string)
		return v
	}
	delivery := "unknown"
	if lc.Body["delivery"] == "failed" {
		delivery = "failed"
	}
	return ports.PromptOut{TurnID: s("turn_id"), MessageID: s("message_id"), Delivery: delivery}, nil
}

func ManagerLiveness(ctx context.Context, s *db.CoreStore, botID string) (string, error) {
	var out string
	err := s.Read(func(q db.CoreConn) error {
		run, err := db.ActiveRun(ctx, q, botID)
		if err != nil {
			return err
		}
		switch {
		case run == nil:
			out = "stopped"
			return nil
		case run.State == "starting":
			out = "starting"
			return nil
		case run.State != "running":
			out = "stopped"
			return nil
		case run.AgentStatus == "working" || run.AgentStatus == "blocked":
			out = "busy"
			return nil
		}
		t, err := db.InFlightTurn(ctx, q, run.ID)
		if err != nil {
			return err
		}
		out = "idle"
		if t != nil {
			out = "busy"
		}
		return nil
	})
	return out, err
}

func (c *Controller) Notify(ctx context.Context) {
	sup, err := store.GetOrInit(ctx, c.d.Store)
	if err != nil || sup.BotID == nil {
		return
	}
	manager := *sup.BotID
	cfg := c.d.Config()
	maxAttempts := cfg.NotifyMaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	now := isoAt(c.now())
	responderConfigured, err := store.ResponderConfigured(ctx, c.d.Store)
	if err != nil {
		c.d.Log.Warn("supervisor notify cannot read whether the responder is configured; skipping this tick", "error", err)
		return
	}
	pending, err := store.PatrolDueFor(ctx, c.d.Store, store.RolePatrol, responderConfigured, now, maxAttempts)
	if err != nil {
		return
	}
	wakes := false
	for _, e := range pending {
		if e.Wake == nil || *e.Wake != 0 {
			wakes = true
			break
		}
	}
	if !wakes {
		return
	}
	if !notifyDue(sup.LastNotifyAt, cfg.NotifyIntervalSecs, c.now()) {
		c.d.Log.Debug("supervisor notify throttled; events stay pending", "interval", cfg.NotifyIntervalSecs, "pending", len(pending))
		return
	}
	if live, err := ManagerLiveness(ctx, c.d.Store, manager); err != nil || live != "idle" {
		return
	}
	ids := make([]string, len(pending))
	batch := make([]NotifyBatchRow, len(pending))
	var attempt int64
	for i, e := range pending {
		ids[i] = e.ID
		batch[i] = NotifyBatchRow{ID: e.ID, Attempts: e.NotifyAttempts}
		if e.NotifyAttempts > attempt {
			attempt = e.NotifyAttempts
		}
	}
	crid := InboxNotifyCRID("agm-inbox-", batch)
	sender := responder.DaemonSender
	out, err := owedAsUnknown(c.d.Turns.PromptRelayed(ctx, manager, digest(pending), crid, []string{}, &sender))
	switch {
	case err != nil:
		wait := int64(notifyBackoff(attempt).Seconds())
		_ = store.DeferNotify(ctx, c.d.Store, ids, c.isoIn(wait), fmt.Sprintf("%v", err))
		c.d.Log.Debug("supervisor notify deferred; events stay pending", "error", err)
	case out.Delivery == "failed":
		wait := int64(notifyBackoff(attempt).Seconds())
		_ = store.DeferNotify(ctx, c.d.Store, ids, c.isoIn(wait), "delivery failed")
		c.d.Log.Warn("supervisor notify reported a failed delivery; events stay pending", "attempt", attempt)
	default:
		n, err := store.MarkRoleDelivered(ctx, c.d.Store, ids, store.RolePatrol, out.TurnID, out.Delivery)
		if err != nil {
			n = 0
		}
		_ = store.SetLastNotify(ctx, c.d.Store, db.Now())
		_ = store.RecordRoleWake(ctx, c.d.Store, store.RolePatrol, n, wakeReason(pending))
	}
}

func (c *Controller) handledNotifyCompletedAfterFailures(ctx context.Context, role string, failed map[string]struct{}) bool {
	if len(failed) == 0 {
		return false
	}
	ordered := make([]string, 0, len(failed))
	for id := range failed {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	stmt := strings.Replace(handledNotifyAfterFailures, "{ids}", strings.TrimSuffix(strings.Repeat("?,", len(ordered)), ","), 1)
	args := []any{store.SupervisorID, role}
	for _, id := range ordered {
		args = append(args, id)
	}
	var found int64
	err := c.d.Store.Read(func(q db.CoreConn) error {
		return scanOne(ctx, q, stmt, args, &found)
	})
	return err == nil && found != 0
}

type notifyRound struct {
	failed       map[string]struct{}
	anyCompleted bool
}

func owner(claimed, role *string) *string {
	if claimed != nil {
		return claimed
	}
	return role
}

func ownerOrDefault(claimed, role *string) string {
	if o := owner(claimed, role); o != nil {
		return *o
	}
	return policy.RolePatrol
}

func (c *Controller) RecoverUnacked(ctx context.Context) {
	deadline := int64(c.d.Config().NotifyAckDeadlineSecs)
	delivered, err := store.DeliveredInbox(ctx, c.d.Store)
	if err != nil {
		return
	}
	rounds := map[string]*notifyRound{}
	roundOf := func(role string) *notifyRound {
		r, ok := rounds[role]
		if !ok {
			r = &notifyRound{failed: map[string]struct{}{}}
			rounds[role] = r
		}
		return r
	}
	for _, e := range delivered {
		if ctx.Err() != nil {
			return
		}
		if e.NotifyTurnID == nil {
			continue
		}
		turnID := *e.NotifyTurnID
		var turn *db.Turn
		if err := c.d.Store.Read(func(q db.CoreConn) error {
			var err error
			turn, err = db.Fetch[db.Turn](ctx, q, turnID)
			return err
		}); err != nil {
			c.d.Log.Warn("cannot read the notify turn; leaving the event for the next pass", "event", e.ID, "turn", turnID, "error", err)
			continue
		}
		why := ""
		switch {
		case turn == nil:
			why = "notify turn is gone"
		case turn.Status == "failed":
			why = "notify turn did not complete"
		case turn.Status == "in_flight" || turn.Status == "queued":
		default:
			at := e.UpdatedAt
			if e.DeliveredAt != nil {
				at = *e.DeliveredAt
			}
			age := int64(1<<63 - 1)
			if t, ok := parseTS(at); ok {
				age = int64(c.now().Sub(t).Seconds())
			}
			if age >= deadline {
				why = "delivered but never acknowledged"
			}
		}
		if role := owner(e.ClaimedBy, e.Role); role != nil {
			r := roundOf(*role)
			switch {
			case turn != nil && turn.Status == "failed":
				r.failed[turnID] = struct{}{}
			case turn != nil && turn.Status != "in_flight" && turn.Status != "queued":
				r.anyCompleted = true
			}
		}
		if why == "" {
			continue
		}
		age := ageSecs(e.CreatedAt, c.now())
		if !KeepRecovering(e.NotifyAttempts, age) {
			c.giveUpOn(ctx, e, why, age)
			continue
		}
		if ok, _ := store.RequeueInbox(ctx, c.d.Store, e.ID, why); ok {
			c.d.Log.Warn("re-queueing an unanswered notification", "event", e.ID, "attempts", e.NotifyAttempts, "why", why)
		}
	}
	for _, role := range policy.Watched {
		if r, ok := rounds[role]; ok && r.anyCompleted {
			continue
		}
		failed := map[string]struct{}{}
		if f, ok := c.d.Faults.Snapshot(role); ok {
			for id := range f.FailedTurns {
				failed[id] = struct{}{}
			}
		}
		if r, ok := rounds[role]; ok {
			for id := range r.failed {
				failed[id] = struct{}{}
			}
		}
		if c.handledNotifyCompletedAfterFailures(ctx, role, failed) {
			roundOf(role).anyCompleted = true
		}
	}
	for role, r := range rounds {
		if policy.IsWatched(role) {
			c.d.Faults.NoteNotifyRound(role, r.failed, r.anyCompleted)
		}
	}
}

func (c *Controller) giveUpOn(ctx context.Context, e store.InboxRow, why string, age int64) {
	own := ownerOrDefault(e.ClaimedBy, e.Role)
	to := store.RoleResponder
	if r, ok := store.ParseRole(own); ok && r == store.RoleResponder {
		to = store.RolePatrol
	}
	p := payloadObject(e.PayloadJSON)
	var waiting any
	if s, ok := p["from_name"].(string); ok {
		waiting = s
	} else if s, ok := p["from_bot_id"].(string); ok {
		waiting = s
	} else {
		waiting = optAny(e.BotID)
	}
	n := map[string]any{
		"to_role": to.AsStr(), "event_id": e.ID, "event_kind": e.Kind, "owner_role": own,
		"deliveries": e.NotifyAttempts, "open_secs": age, "waiting_for": waiting,
		"why":    fmt.Sprintf("送了 %d 次都沒有人 ack（最後一次：%s），已停止自動補送", e.NotifyAttempts, why),
		"action": fmt.Sprintf("`bin/agm inbox --all` 找 event_id=%s：確認 %s 是不是還在讀得到通知（沒在跑就拉起來），處理完直接 ack 那一則", e.ID, own),
	}
	moved, err := store.GiveUpInboxAndNotify(ctx, c.d.Store, e.ID, why, "inbox_gave_up:"+e.ID, e.AssignmentID, e.BotID, n)
	if err != nil {
		c.d.Log.Warn("could not record giving up on an unacknowledged notification; will look again", "event", e.ID, "error", err)
		return
	}
	if !moved {
		return
	}
	c.d.Log.Error("giving up on re-delivering an unacknowledged notification; asking the other role to look", "event", e.ID, "kind", e.Kind, "owner", own, "attempts", e.NotifyAttempts, "why", why)
	c.emit("supervisor_changed", map[string]any{"inbox_gave_up": e.ID, "to_role": to.AsStr()})
}
