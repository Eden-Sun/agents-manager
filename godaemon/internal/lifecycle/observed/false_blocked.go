package observed

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type clearState struct {
	since *string
	first ports.MonoTime
	reads uint32
}

func (t *Tracker) forgetClear(run ports.RunID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.clear, run)
}

func (t *Tracker) readVisible(ctx context.Context, run db.Run, pane string) (Client, string, bool) {
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client, err := t.d.Host.ClientFor(rctx, run)
	if err != nil {
		return nil, "", false
	}
	read, err := client.Read(rctx, pane, "visible", 80)
	if err != nil || read.PaneID != pane || read.Source != "visible" || (read.Format != "text" && read.Format != "ansi") || read.Truncated {
		return nil, "", false
	}
	return client, composer.StripANSI(read.Text), true
}

func (t *Tracker) noteClear(run db.Run) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.clear[run.ID]
	if !ok || !eqp(e.since, run.AgentStatusSince) {
		e = clearState{since: run.AgentStatusSince, first: t.d.Clock.MonoNow()}
	}
	e.reads++
	t.clear[run.ID] = e
	if e.reads == 1 {
		slog.Debug("herdr says blocked but the pane shows nothing to answer; confirming on the next read", "run", run.ID)
	}
	return e.reads >= 2 && t.d.Clock.Since(e.first) >= falseBlockMinSpan
}

func (t *Tracker) SettleFalseBlocked(ctx context.Context, run db.Run) (bool, error) {
	if run.State != "running" || run.EndedAt != nil || run.AgentStatus != "blocked" {
		t.forgetClear(run.ID)
		return false, nil
	}
	if t.MenuOwned(run.ID) || t.d.Host.BlockedReasonSet(run.ID) {
		t.forgetClear(run.ID)
		return false, nil
	}
	claude, err := t.isClaude(ctx, run.BotID)
	if err != nil {
		return false, err
	}
	if !claude || run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return false, nil
	}
	pane := *run.PaneID
	st, err := t.capture(ctx, run)
	if err != nil {
		return false, err
	}
	client, plain, ok := t.readVisible(ctx, run, pane)
	if !ok || tuiprompts.ScreenHasAnswerablePrompt(plain) {
		t.forgetClear(run.ID)
		return false, nil
	}
	if !t.noteClear(run) {
		return false, nil
	}
	busy := t.d.Screen.IsScreenBusy(plain) && t.d.Screen.StillBusy(plain)
	idleOK := false
	if !busy && (t.d.Screen.PaneAwaitsInput("claude", plain) || t.d.Screen.ComposerVisible(plain)) {
		live, err := t.inFlight(ctx, run.ID)
		if err != nil {
			return false, err
		}
		idleOK = live == nil
	}
	target := "unknown"
	if busy {
		target = "working"
	} else if idleOK {
		target = "idle"
	}
	guard, ok := t.d.Locks.TryLockBot(run.BotID)
	if !ok {
		return false, nil
	}
	fence := client.Fence()
	applied := false
	current, err := t.d.Host.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		host, err := t.botHost(ctx, run.BotID)
		if err != nil || host != string(fence.HostID) {
			return err
		}
		fresh, err := t.fetchRun(ctx, run.ID)
		if err != nil || fresh == nil {
			return err
		}
		same, err := t.matches(ctx, st, *fresh)
		if err != nil || !same || fresh.AgentStatus != "blocked" {
			return err
		}
		var since *string
		err = t.d.Store.Write(ctx, func(q db.CoreConn) error {
			res, err := q.ExecContext(ctx, `UPDATE runs SET agent_status=? WHERE id=? AND state='running' AND ended_at IS NULL
             AND agent_status='blocked' AND agent_status_since IS ? AND pane_id IS ? AND herdr_session IS ?
             AND native_session_id IS ? AND terminal_id IS ? AND host IS ? AND host_generation IS ?
             AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                        WHERE b.id=runs.bot_id AND b.kind IN ('claude','muse-claude') AND b.deleted_at IS NULL AND p.host=?)
             AND (?='working' OR ?='unknown' OR NOT EXISTS(SELECT 1 FROM turns WHERE run_id=runs.id AND status='in_flight'))`,
				target, fresh.ID, fresh.AgentStatusSince, st.run.PaneID, st.run.HerdrSession, st.run.NativeSessionID,
				st.run.TerminalID, st.host, st.generation, fence.HostID, target, target)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil || n != 1 {
				return err
			}
			applied = true
			rows, err := q.QueryContext(ctx, "SELECT agent_status_since FROM runs WHERE id=?", fresh.ID)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				if err := rows.Scan(db.StrictDests(&since)...); err != nil {
					return err
				}
			}
			return rows.Err()
		})
		if err != nil {
			return err
		}
		if applied {
			t.put(falseKey(fresh.ID), owner{stamp: st, since: since, authority: fence})
		}
		return nil
	})
	guard.Unlock()
	t.forgetClear(run.ID)
	if err != nil {
		return false, err
	}
	applied = applied && current
	if applied {
		slog.Info("herdr reported blocked but nothing on screen can be answered; settled the run status", "run", run.ID, "pane", pane, "status", target, "basis", "no answerable prompt on the pane")
		t.d.Host.ForgetBlockedReason(run.ID)
		t.d.Host.ForgetChildAlerts(run.BotID)
		t.d.Host.BotStatusChanged(ctx, run.BotID)
		if target == "idle" {
			t.d.Host.ScheduleFlushQueued(run.BotID)
		}
	}
	return applied, nil
}

func (t *Tracker) ReblockIfPrompt(ctx context.Context, run db.Run) (bool, error) {
	key := falseKey(run.ID)
	prior, ok := t.receipt(key)
	if !ok {
		return false, nil
	}
	if run.State != "running" || run.EndedAt != nil || run.AgentStatus == "blocked" || !eqp(run.AgentStatusSince, prior.since) {
		t.forget(key, prior)
		return false, nil
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return false, nil
	}
	pane := *run.PaneID
	client, plain, ok := t.readVisible(ctx, run, pane)
	if !ok || !tuiprompts.ScreenHasAnswerablePrompt(plain) {
		return false, nil
	}
	guard, ok := t.d.Locks.TryLockBot(run.BotID)
	if !ok {
		return false, nil
	}
	fence := client.Fence()
	applied := false
	current, err := t.d.Host.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		host, err := t.botHost(ctx, run.BotID)
		if err != nil || host != string(fence.HostID) {
			return err
		}
		fresh, err := t.fetchRun(ctx, run.ID)
		if err != nil || fresh == nil {
			return err
		}
		same, err := t.matches(ctx, prior.stamp, *fresh)
		if err != nil {
			return err
		}
		if !prior.authority.SameAuthority(fence) || !same || !eqp(fresh.AgentStatusSince, prior.since) {
			t.forget(key, prior)
			return nil
		}
		applied, err = t.exec(ctx, `UPDATE runs SET agent_status='blocked' WHERE id=? AND state='running' AND ended_at IS NULL
             AND agent_status IN ('working','idle','unknown') AND agent_status_since IS ? AND pane_id IS ? AND herdr_session IS ?
             AND native_session_id IS ? AND terminal_id IS ? AND host IS ? AND host_generation IS ?
             AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                        WHERE b.id=runs.bot_id AND b.kind IN ('claude','muse-claude') AND b.deleted_at IS NULL AND p.host=?)`,
			fresh.ID, prior.since, prior.stamp.run.PaneID, prior.stamp.run.HerdrSession, prior.stamp.run.NativeSessionID,
			prior.stamp.run.TerminalID, prior.stamp.host, prior.stamp.generation, fence.HostID)
		if err != nil {
			return err
		}
		if applied {
			t.forget(key, prior)
		}
		return nil
	})
	guard.Unlock()
	if err != nil {
		return false, err
	}
	applied = applied && current
	if applied {
		slog.Info("a prompt appeared on a pane whose false blocked had been settled; restored blocked", "run", run.ID, "pane", pane)
		t.d.Host.BotStatusChanged(ctx, run.BotID)
	}
	return applied, nil
}
