package observed

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

const PointMenuBeforeCAS racepoint.Point = "observed_menu_before_cas"

var ErrPermissionObservationBusy = errors.New("permission screen observation busy")

func (t *Tracker) ObserveMenu(ctx context.Context, run db.Run) (bool, error) {
	ok, err := t.observeMenuInner(ctx, run, nil, nil)
	if err != nil {
		t.resetMenuClearCount(menuKey(run.ID))
	}
	return ok, err
}

func (t *Tracker) ObservePermissionNotification(ctx context.Context, run db.Run, at time.Time) error {
	turn, err := t.inFlight(ctx, run.ID)
	if err != nil {
		return err
	}
	if turn == nil || turn.Delivery != "ok" {
		return nil
	}
	_, err = t.observeMenuInner(ctx, run, &turn.ID, &at)
	return err
}

func (t *Tracker) observeMenuInner(ctx context.Context, run db.Run, expected *string, at *time.Time) (bool, error) {
	key := menuKey(run.ID)
	status := run.AgentStatus
	if run.State != "running" || (status != "idle" && status != "unknown" && status != "blocked" && !(expected != nil && status == "working")) {
		return false, nil
	}
	if status == "blocked" && !t.MenuOwned(run.ID) {
		return false, nil
	}
	claude, err := t.isClaude(ctx, run.BotID)
	if err != nil {
		return false, err
	}
	if !claude {
		return false, nil
	}
	if status != "blocked" {
		turn, err := t.eligibleMenuTurn(ctx, run)
		if err != nil {
			return false, err
		}
		if turn == nil {
			return false, nil
		}
	}
	st, err := t.capture(ctx, run)
	if err != nil {
		return false, err
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		t.resetMenuClearCount(key)
		return false, nil
	}
	pane := *run.PaneID
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	client, cerr := t.d.Host.ClientFor(rctx, run)
	var read PaneRead
	var rerr error = cerr
	if cerr == nil {
		read, rerr = client.Read(rctx, pane, "visible", 80)
	}
	cancel()
	if rerr != nil || read.PaneID != pane || read.Source != "visible" || (read.Format != "text" && read.Format != "ansi") || read.Truncated {
		t.resetMenuClearCount(key)
		return true, nil
	}
	plain := composer.StripANSI(read.Text)
	if otherMenuOwner(plain) {
		if expected == nil {
			if o, ok := t.receipt(key); ok {
				t.forget(key, o)
			}
		}
		return true, nil
	}
	var open bool
	if expected != nil {
		_, open = tuiprompts.PermissionPrompt(plain)
	} else {
		open = delivery.ClaudeOpenChoiceMenu(plain)
	}
	if expected != nil && !open {
		return true, nil
	}
	clear := !open && (t.d.Screen.PaneAwaitsInput("claude", plain) || t.d.Screen.StillBusy(plain))
	if !open && !clear {
		t.resetMenuClearCount(key)
		return true, nil
	}
	guard, ok := t.d.Locks.TryLockBot(run.BotID)
	if !ok {
		if expected != nil {
			return false, ErrPermissionObservationBusy
		}
		t.resetMenuClearCount(key)
		return true, nil
	}
	defer guard.Unlock()
	fence := client.Fence()
	changed := false
	current, err := t.d.Host.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		var err error
		changed, err = t.menuTransition(ctx, run, st, fence, key, open, expected, at)
		return err
	})
	if err != nil {
		return false, err
	}
	if !current {
		t.resetMenuClearCount(key)
		changed = false
	}
	if changed {
		t.d.Host.BotStatusChanged(ctx, run.BotID)
	}
	return true, nil
}

func (t *Tracker) menuTransition(ctx context.Context, run db.Run, st stamp, fence ports.HostFence, key string, open bool, expected *string, at *time.Time) (bool, error) {
	host, err := t.botHost(ctx, run.BotID)
	if err != nil {
		return false, err
	}
	if host != string(fence.HostID) {
		t.resetMenuClearCount(key)
		return false, nil
	}
	fresh, err := t.fetchRun(ctx, run.ID)
	if err != nil {
		return false, err
	}
	if fresh == nil {
		t.resetMenuClearCount(key)
		return false, nil
	}
	same, err := t.matches(ctx, st, *fresh)
	if err != nil {
		return false, err
	}
	if !same {
		t.resetMenuClearCount(key)
		return false, nil
	}
	if at != nil {
		d := t.d.Clock.Now().Sub(*at)
		if d < 0 {
			d = -d
		}
		if d > 120*time.Second {
			return false, nil
		}
	}
	if expected != nil && st.generation != nil {
		if now, ok := t.d.Host.TargetEpoch(ctx, fence); ok && now != *st.generation {
			return false, nil
		}
	}
	prior, hasPrior := t.receipt(key)
	if hasPrior {
		ok, err := t.matches(ctx, prior.stamp, *fresh)
		if err != nil {
			return false, err
		}
		if fresh.AgentStatus != "blocked" || !eqp(fresh.AgentStatusSince, prior.since) || !prior.authority.SameAuthority(fence) || !ok {
			t.forget(key, prior)
			if expected == nil || fresh.AgentStatus == "blocked" {
				return false, nil
			}
			hasPrior = false
		}
	}
	if open {
		return t.menuBlock(ctx, *fresh, st, fence, key, hasPrior, expected, at)
	}
	if !hasPrior {
		return false, nil
	}
	return t.menuUnblock(ctx, *fresh, prior, fence, key)
}

func (t *Tracker) menuBlock(ctx context.Context, fresh db.Run, st stamp, fence ports.HostFence, key string, hasPrior bool, expected *string, at *time.Time) (bool, error) {
	if hasPrior {
		t.resetMenuClearCount(key)
		return false, nil
	}
	if fresh.AgentStatus != "idle" && fresh.AgentStatus != "unknown" && !(expected != nil && fresh.AgentStatus == "working") {
		return false, nil
	}
	turn, err := t.eligibleMenuTurn(ctx, fresh)
	if err != nil || turn == nil {
		return false, err
	}
	if expected != nil && *expected != *turn {
		return false, nil
	}
	racepoint.Hit(ctx, PointMenuBeforeCAS, fresh.ID)
	var atStr *string
	if at != nil {
		s := at.UTC().Format(time.RFC3339Nano)
		atStr = &s
	}
	applied := false
	var since *string
	err = t.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, `UPDATE runs SET agent_status='blocked' WHERE id=? AND state='running' AND ended_at IS NULL
                 AND agent_status=? AND agent_status_since IS ? AND pane_id IS ? AND herdr_session IS ?
                 AND native_session_id IS ? AND terminal_id IS ? AND host IS ? AND host_generation IS ?
                 AND (? IS NULL OR ABS((julianday('now') - julianday(?)) * 86400) <= 120)
                 AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                            WHERE b.id=runs.bot_id AND b.kind IN ('claude','muse-claude') AND b.deleted_at IS NULL AND p.host=?)
                 AND ?=(SELECT id FROM turns WHERE run_id=runs.id ORDER BY created_at DESC,id DESC LIMIT 1)
                 AND EXISTS(SELECT 1 FROM turns t WHERE t.id=? AND t.run_id=runs.id AND (?=0 OR (t.status='in_flight' AND t.delivery='ok')) AND (
                       (t.status='in_flight' AND t.delivery='ok') OR
                       (NOT EXISTS(SELECT 1 FROM turns live WHERE live.run_id=runs.id AND live.status='in_flight')
                        AND (t.status='completed_fallback' OR (t.status IN ('completed','failed') AND t.completed_at>=?)))))`,
			fresh.ID, fresh.AgentStatus, fresh.AgentStatusSince, st.run.PaneID, st.run.HerdrSession, st.run.NativeSessionID,
			st.run.TerminalID, st.host, st.generation, atStr, atStr, fence.HostID, *turn, *turn, expected != nil, db.IsoIn(-1800))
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
		return false, err
	}
	if applied {
		t.put(key, owner{stamp: st, turn: *turn + ":0", since: since, authority: fence})
	}
	return applied, nil
}

func (t *Tracker) menuUnblock(ctx context.Context, fresh db.Run, prior owner, fence ports.HostFence, key string) (bool, error) {
	turn, count := prior.turn, "0"
	for i := len(prior.turn) - 1; i >= 0; i-- {
		if prior.turn[i] == ':' {
			turn, count = prior.turn[:i], prior.turn[i+1:]
			break
		}
	}
	latest, err := t.latestTurnOf(ctx, fresh.ID)
	if err != nil {
		return false, err
	}
	if latest == nil || latest.id != turn {
		t.forget(key, prior)
		return false, nil
	}
	if count != "1" {
		t.mu.Lock()
		if cur, ok := t.owned[key]; ok && eqp(cur.since, prior.since) && cur.turn == prior.turn {
			cur.turn = turn + ":1"
			t.owned[key] = cur
		}
		t.mu.Unlock()
		return false, nil
	}
	applied, err := t.exec(ctx, `UPDATE runs SET agent_status='unknown' WHERE id=? AND state='running' AND ended_at IS NULL
             AND agent_status='blocked' AND agent_status_since IS ? AND pane_id IS ? AND herdr_session IS ?
             AND native_session_id IS ? AND terminal_id IS ? AND host IS ? AND host_generation IS ?
             AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                        WHERE b.id=runs.bot_id AND b.kind IN ('claude','muse-claude') AND b.deleted_at IS NULL AND p.host=?)
             AND ?=(SELECT id FROM turns WHERE run_id=runs.id ORDER BY created_at DESC,id DESC LIMIT 1)`,
		fresh.ID, prior.since, prior.stamp.run.PaneID, prior.stamp.run.HerdrSession, prior.stamp.run.NativeSessionID,
		prior.stamp.run.TerminalID, prior.stamp.host, prior.stamp.generation, fence.HostID, turn)
	if err != nil {
		return false, err
	}
	if applied {
		t.forget(key, prior)
	}
	return applied, nil
}
