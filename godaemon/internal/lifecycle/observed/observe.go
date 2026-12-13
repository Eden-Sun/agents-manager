package observed

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (t *Tracker) Observe(ctx context.Context, client Client, st stamp, turn ports.TurnID, kind, text string) error {
	if kinds.Harness(kind) != "claude" || Menu(text) || !t.d.Screen.IsScreenBusy(text) || !t.d.Screen.StillBusy(text) {
		return nil
	}
	guard, err := t.d.Locks.LockBot(ctx, st.run.BotID)
	if err != nil {
		return err
	}
	fence := client.Fence()
	changed := false
	var since *string
	current, err := t.d.Host.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		host, err := t.botHost(ctx, st.run.BotID)
		if err != nil || host != string(fence.HostID) {
			return err
		}
		fresh, err := t.fetchRun(ctx, st.run.ID)
		if err != nil || fresh == nil {
			return err
		}
		if ok, err := t.matches(ctx, st, *fresh); err != nil || !ok {
			return err
		}
		cur, err := t.inFlight(ctx, fresh.ID)
		if err != nil || cur == nil || cur.ID != turn || cur.Delivery != "ok" {
			return err
		}
		if fresh.AgentStatus == "working" {
			if prior, ok := t.receipt(fresh.ID); ok {
				same := prior.authority.SameAuthority(fence) && eqp(prior.since, fresh.AgentStatusSince)
				if same {
					same, err = t.matches(ctx, prior.stamp, *fresh)
					if err != nil {
						return err
					}
				}
				if same {
					prior.turn = turn
					t.put(fresh.ID, prior)
				} else {
					t.forget(fresh.ID, prior)
				}
			}
			return nil
		}
		if fresh.AgentStatus != "idle" && fresh.AgentStatus != "unknown" {
			return nil
		}
		return t.d.Store.Write(ctx, func(q db.CoreConn) error {
			res, err := q.ExecContext(ctx, `UPDATE runs SET agent_status='working' WHERE id=? AND state='running' AND ended_at IS NULL
             AND agent_status=? AND agent_status_since IS ? AND pane_id IS ? AND herdr_session IS ?
             AND native_session_id IS ? AND terminal_id IS ? AND host IS ? AND host_generation IS ?
             AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                        WHERE b.id=runs.bot_id AND b.kind IN ('claude','muse-claude') AND b.deleted_at IS NULL AND p.host=?)
             AND EXISTS(SELECT 1 FROM turns WHERE id=? AND run_id=runs.id AND status='in_flight' AND delivery='ok')`,
				fresh.ID, fresh.AgentStatus, fresh.AgentStatusSince, st.run.PaneID, st.run.HerdrSession,
				st.run.NativeSessionID, st.run.TerminalID, st.host, st.generation, fence.HostID, turn)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil || n != 1 {
				return err
			}
			changed = true
			rows, err := q.QueryContext(ctx, "SELECT agent_status_since FROM runs WHERE id=?", fresh.ID)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				return rows.Scan(db.StrictDests(&since)...)
			}
			return rows.Err()
		})
	})
	if err == nil && current && changed {
		t.put(st.run.ID, owner{stamp: st, turn: turn, since: since, authority: fence})
		slog.Info("repaired stale cached agent status from live pane", "run", st.run.ID, "turn", turn, "basis", "is_screen_busy/live_footer")
	}
	guard.Unlock()
	if err != nil {
		return err
	}
	if current && changed {
		t.d.Host.BotStatusChanged(ctx, st.run.BotID)
	}
	return nil
}

func (t *Tracker) Finish(ctx context.Context, run ports.RunID, turn ports.TurnID) (bool, error) {
	prior, ok := t.receipt(run)
	if !ok || prior.turn != turn {
		return true, nil
	}
	fresh, err := t.fetchRun(ctx, run)
	if err != nil {
		return false, err
	}
	if fresh == nil {
		t.forget(run, prior)
		return true, nil
	}
	matches, err := t.matches(ctx, prior.stamp, *fresh)
	if err != nil {
		return false, err
	}
	if !matches || fresh.AgentStatus != "working" || !eqp(fresh.AgentStatusSince, prior.since) {
		t.forget(run, prior)
		return true, nil
	}
	if cur, err := t.inFlight(ctx, run); err != nil || cur != nil {
		return true, err
	}
	client, err := t.d.Host.ClientFor(ctx, *fresh)
	if err != nil {
		return false, err
	}
	fence := client.Fence()
	if !prior.authority.SameAuthority(fence) {
		t.forget(run, prior)
		return true, nil
	}
	if fresh.PaneID == nil {
		return true, nil
	}
	screen, err := client.Read(ctx, *fresh.PaneID, "recent_unwrapped", 160)
	if err != nil {
		return false, err
	}
	if Menu(screen.Text) || t.d.Screen.StillBusy(screen.Text) ||
		!(t.d.Screen.PaneAwaitsInput("claude", screen.Text) || t.d.Screen.ComposerVisible(screen.Text)) {
		return false, nil
	}
	guard, err := t.d.Locks.LockBot(ctx, fresh.BotID)
	if err != nil {
		return false, err
	}
	changed := false
	current, err := t.d.Host.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		host, err := t.botHost(ctx, fresh.BotID)
		if err != nil || host != string(fence.HostID) {
			return err
		}
		return t.d.Store.Write(ctx, func(q db.CoreConn) error {
			res, err := q.ExecContext(ctx, `UPDATE runs SET agent_status='idle' WHERE id=? AND state='running' AND ended_at IS NULL
             AND agent_status='working' AND agent_status_since IS ? AND pane_id IS ? AND herdr_session IS ?
             AND native_session_id IS ? AND terminal_id IS ? AND host IS ? AND host_generation IS ?
             AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                        WHERE b.id=runs.bot_id AND b.kind IN ('claude','muse-claude') AND b.deleted_at IS NULL AND p.host=?)
             AND EXISTS(SELECT 1 FROM turns WHERE id=? AND run_id=runs.id AND status NOT IN('queued','in_flight'))
             AND NOT EXISTS(SELECT 1 FROM turns WHERE run_id=runs.id AND status='in_flight')`,
				run, prior.since, prior.stamp.run.PaneID, prior.stamp.run.HerdrSession, prior.stamp.run.NativeSessionID,
				prior.stamp.run.TerminalID, prior.stamp.host, prior.stamp.generation, fence.HostID, turn)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			changed = err == nil && n == 1
			return err
		})
	})
	changed = changed && current
	if changed {
		t.mu.Lock()
		if p, ok := t.owned[run]; ok && p.turn == turn && eqp(p.since, prior.since) {
			delete(t.owned, run)
		}
		t.mu.Unlock()
	}
	guard.Unlock()
	if err != nil {
		return false, err
	}
	if changed {
		t.d.Host.BotStatusChanged(ctx, fresh.BotID)
		t.d.Host.ScheduleFlushQueued(fresh.BotID)
	}
	_, still := t.receipt(run)
	return changed || !still, nil
}
