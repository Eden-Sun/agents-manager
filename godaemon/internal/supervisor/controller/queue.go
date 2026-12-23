package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const selectQueuedTurn = "SELECT status, created_at FROM turns WHERE id=?"

func (c *Controller) BlockStaleQueues(ctx context.Context) {
	limit := int64(c.d.Config().AssignmentQueueWaitSecs)
	open, err := store.OpenAssignments(ctx, c.d.Store)
	if err != nil {
		c.readFailed(ctx, "stale queued assignments", err)
		return
	}
	for _, a := range open {
		if ctx.Err() != nil {
			return
		}
		if a.Status != "delivered" || a.Delivery == nil || *a.Delivery != "queued" || a.TurnID == nil {
			continue
		}
		turnID := *a.TurnID
		var status, createdAt string
		found := false
		if err := c.d.Store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, selectQueuedTurn, turnID)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				found = true
				if err := rows.Scan(db.StrictDests(&status, &createdAt)...); err != nil {
					return err
				}
			}
			return rows.Err()
		}); err != nil || !found || status != "queued" {
			continue
		}
		var waited int64
		if t, ok := parseTS(createdAt); ok {
			waited = int64(c.now().Sub(t) / time.Second)
		}
		if waited < limit {
			continue
		}
		b, err := c.bot(ctx, a.TargetBotID)
		if err != nil {
			c.d.Log.Warn("讀不到目標 bot：這一輪不判排隊保險絲，下一拍再看", "assignment", a.ID, "bot", a.TargetBotID, "error", err)
			continue
		}
		var hit *quota.LimitHit
		if b != nil {
			hit, err = c.d.Turns.BlockingQuotaHit(ctx, b.ID, turnID)
			if err != nil {
				c.d.Log.Warn("cannot read the quota hold of the queued turn", "assignment", a.ID, "turn", turnID, "error", err)
				hit = nil
			}
		}
		var holding bool
		if hit != nil {
			holding = queue.Bounded(*hit, c.now(), time.Duration(maxQuotaWaitSecs)*time.Second)
		} else {
			holding = c.d.Quota.QuotaRecentlyHeld(a.TargetBotID)
		}
		if holding {
			continue
		}
		var why string
		if hit != nil {
			why = fmt.Sprintf("排進佇列等了 %d 分鐘：目標身份沒有額度（%s），看不到什麼時候回來，沒有送出", waited/60, strings.TrimSpace(hit.Message))
		} else {
			why = fmt.Sprintf("排進佇列等了 %d 分鐘，對方一直沒有回合結束的空檔，沒有送出", waited/60)
		}
		text := fmt.Sprintf("排隊中的這則沒有送出：交辦 %s %s，已停在 blocked，一併撤回，不會再送。", a.ID, why)
		payload := map[string]any{
			"assignment_id": a.ID, "bot_id": a.TargetBotID, "turn_id": turnID, "revoked_turn_id": turnID,
			"waited_s": waited, "reason": why, "status": "blocked", "needs_review": true,
			"hint": "排著的那則已撤回，不會再送。等那顆 bot 空下來再派一次（followup），或改派給別人。",
		}
		key := fmt.Sprintf("queue_blocked:%s:%s", a.ID, turnID)
		revoked, err := c.revokeAndBlock(ctx, a.ID, turnID, why, text, &notice{key: key, payload: payload})
		switch {
		case err != nil:
			c.d.Log.Warn("could not block a stale queued assignment", "assignment", a.ID, "error", err)
		case revoked != nil:
			c.d.Log.Warn("排隊太久：撤回排著的 prompt，交辦停在 blocked", "assignment", a.ID, "bot", a.TargetBotID, "waited_s", waited)
			c.d.Turns.AnnounceRevoked(ctx, turnID, *revoked)
			c.emit("supervisor_changed", map[string]any{"assignment_id": a.ID, "status": "blocked"})
		}
	}
}

type notice struct {
	key     string
	payload map[string]any
}

func (c *Controller) revokeAndBlock(ctx context.Context, assignmentID, turnID, why, text string, n *notice) (*queue.Revoked, error) {
	var out *queue.Revoked
	err := c.d.Store.Write(ctx, func(q db.CoreConn) error {
		revoked, err := queue.RevokeQueuedTurnTx(ctx, q, turnID, text)
		if err != nil || revoked == nil {
			return err
		}
		blocked, err := store.BlockStaleQueue(ctx, q, assignmentID, why)
		if err != nil {
			return err
		}
		if !blocked {
			return errRollback
		}
		if n != nil {
			bot, err := targetBotOf(ctx, q, assignmentID)
			if err != nil {
				return err
			}
			aid, tid := assignmentID, turnID
			if _, _, err := supervisorinbox.PushInboxTx(ctx, q, n.key, "assignment_undeliverable", &aid, &bot, &tid, n.payload); err != nil {
				return err
			}
		}
		out = revoked
		return nil
	})
	if err == errRollback {
		return nil, nil
	}
	return out, err
}

const selectTargetBotOf = "SELECT target_bot_id FROM supervisor_assignments WHERE id=?"

func targetBotOf(ctx context.Context, q db.CoreConn, id string) (string, error) {
	var bot string
	err := scanOne(ctx, q, selectTargetBotOf, []any{id}, &bot)
	return bot, err
}

func (c *Controller) DrainQueue(ctx context.Context) {
	held, unreadable, err := c.d.Maint.WindowHeld(ctx)
	if err == nil && unreadable == nil && held == nil {
		c.windowClosed(ctx, "no restart window is held")
	}
	open, err := store.OpenAssignments(ctx, c.d.Store)
	if err != nil {
		c.readFailed(ctx, "drain the assignment queue", err)
		return
	}
	for _, a := range open {
		if ctx.Err() != nil {
			return
		}
		if a.Status != "queued" {
			continue
		}
		if a.NextAttemptAt != nil && !c.past(*a.NextAttemptAt) {
			continue
		}
		c.lockedDispatch(ctx, a.ID)
	}
}

func (c *Controller) windowClosed(ctx context.Context, why string) int64 {
	n, err := store.ClearRestartHolds(ctx, c.d.Store)
	if err != nil {
		c.d.Log.Warn("could not lift restart-window holds", "why", why, "error", err)
		return 0
	}
	if n > 0 {
		c.d.Log.Info("restart window closed; held assignments go out on the next pass", "released", n, "why", why)
	}
	return n
}
