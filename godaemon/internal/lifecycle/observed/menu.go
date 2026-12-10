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
)

const (
	sqlMenuLatestTurn = "SELECT id,status,completed_at,delivery FROM turns WHERE run_id=? ORDER BY created_at DESC,id DESC LIMIT 1"
	sqlMenuLatestID   = "SELECT id FROM turns WHERE run_id=? ORDER BY created_at DESC,id DESC LIMIT 1"
	sqlMenuSince      = "SELECT agent_status_since FROM runs WHERE id=?"
	sqlMenuBlock      = `UPDATE runs SET agent_status='blocked' WHERE id=? AND state='running' AND ended_at IS NULL
                 AND agent_status=? AND agent_status_since IS ? AND pane_id IS ? AND herdr_session IS ?
                 AND native_session_id IS ? AND terminal_id IS ? AND host IS ? AND host_generation IS ?
                 AND (? IS NULL OR ABS((julianday('now') - julianday(?)) * 86400) <= 120)
                 AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                            WHERE b.id=runs.bot_id AND b.kind='claude' AND b.deleted_at IS NULL AND p.host=?)
                 AND ?=(SELECT id FROM turns WHERE run_id=runs.id ORDER BY created_at DESC,id DESC LIMIT 1)
                 AND EXISTS(SELECT 1 FROM turns t WHERE t.id=? AND t.run_id=runs.id AND (?=0 OR (t.status='in_flight' AND t.delivery='ok')) AND (
                       (t.status='in_flight' AND t.delivery='ok') OR
                       (NOT EXISTS(SELECT 1 FROM turns live WHERE live.run_id=runs.id AND live.status='in_flight')
                        AND (t.status='completed_fallback' OR (t.status IN ('completed','failed') AND t.completed_at>=?)))))`
	sqlMenuRelease = `UPDATE runs SET agent_status='unknown' WHERE id=? AND state='running' AND ended_at IS NULL
             AND agent_status='blocked' AND agent_status_since IS ? AND pane_id IS ? AND herdr_session IS ?
             AND native_session_id IS ? AND terminal_id IS ? AND host IS ? AND host_generation IS ?
             AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                        WHERE b.id=runs.bot_id AND b.kind='claude' AND b.deleted_at IS NULL AND p.host=?)
             AND ?=(SELECT id FROM turns WHERE run_id=runs.id ORDER BY created_at DESC,id DESC LIMIT 1)`
	menuReadTimeout = 5 * time.Second
	menuMaxAgeSecs  = 120
)

var errPermissionBusy = errors.New("permission screen observation busy")

func menuKey(run string) string { return "menu:" + run }

func (t *Tracker) MenuOwned(run string) bool {
	_, ok := t.receipt(menuKey(run))
	return ok
}

func splitCount(turn string) (string, string) {
	if i := strings.LastIndex(turn, ":"); i >= 0 {
		return turn[:i], turn[i+1:]
	}
	return turn, "0"
}

func (t *Tracker) resetMenuClearCount(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if o, ok := t.owned[key]; ok {
		if i := strings.LastIndex(o.turn, ":"); i >= 0 {
			o.turn = o.turn[:i] + ":0"
			t.owned[key] = o
		}
	}
}

func otherMenuOwner(screen string) bool {
	_, cold := tuiprompts.ColdResumeChoice(screen)
	_, rm := tuiprompts.DangerousRmPrompt(screen)
	return cold || tuiprompts.IsAutoModeOffer(screen) || rm || tuiprompts.IsSessionPausedMenu(screen) ||
		tuiprompts.IsSwitchModelDialog(screen) || tuiprompts.IsFeedbackSurvey(screen) || tuiprompts.IsLoginMenu(screen)
}

func stripANSI(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = composer.StripANSI(l)
	}
	return strings.Join(lines, "\n")
}

func (t *Tracker) eligibleMenuTurn(ctx context.Context, run db.Run) (*string, error) {
	var turn, status, delivery string
	var completed *string
	var found bool
	var inFlight *db.Turn
	err := t.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlMenuLatestTurn, run.ID)
		if err != nil {
			return err
		}
		if rows.Next() {
			found = true
			if err := rows.Scan(&turn, &status, &completed, &delivery); err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if !found {
			return nil
		}
		inFlight, err = db.InFlightTurn(ctx, q, run.ID)
		return err
	})
	if err != nil || !found {
		return nil, err
	}
	if status == "in_flight" {
		if inFlight != nil && inFlight.ID == turn && delivery == "ok" {
			return &turn, nil
		}
		return nil, nil
	}
	if inFlight != nil || (status != "completed" && status != "completed_fallback" && status != "failed") {
		return nil, nil
	}
	if status == "completed_fallback" || (completed != nil && *completed >= db.IsoIn(-1800)) {
		return &turn, nil
	}
	return nil, nil
}

func (t *Tracker) ObserveMenu(ctx context.Context, run db.Run) (bool, error) {
	ok, err := t.observeMenu(ctx, run, nil, nil)
	if err != nil {
		t.resetMenuClearCount(menuKey(run.ID))
	}
	return ok, err
}

func (t *Tracker) ObservePermissionNotification(ctx context.Context, run db.Run, at time.Time) error {
	turn, err := t.inFlight(ctx, run.ID)
	if err != nil || turn == nil || turn.Delivery != "ok" {
		return err
	}
	_, err = t.observeMenu(ctx, run, &turn.ID, &at)
	return err
}

func (t *Tracker) observeMenu(ctx context.Context, run db.Run, expected *string, at *time.Time) (bool, error) {
	key := menuKey(run.ID)
	idleLike := run.AgentStatus == "idle" || run.AgentStatus == "unknown" || run.AgentStatus == "blocked"
	if run.State != "running" || (!idleLike && !(expected != nil && run.AgentStatus == "working")) {
		return false, nil
	}
	if run.AgentStatus == "blocked" && !t.MenuOwned(run.ID) {
		return false, nil
	}
	if claude, err := t.isClaude(ctx, run.BotID); err != nil || !claude {
		return false, err
	}
	if run.AgentStatus != "blocked" {
		turn, err := t.eligibleMenuTurn(ctx, run)
		if err != nil || turn == nil {
			return false, err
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
	readCtx, cancel := context.WithTimeout(ctx, menuReadTimeout)
	client, cerr := t.d.Host.ClientFor(readCtx, run)
	var read PaneRead
	var rerr error
	if cerr == nil {
		read, rerr = client.Read(readCtx, pane, "visible", 80)
	}
	cancel()
	if cerr != nil || rerr != nil || read.PaneID != pane || read.Source != "visible" || (read.Format != "text" && read.Format != "ansi") || read.Truncated {
		t.resetMenuClearCount(key)
		return true, nil
	}
	plain := stripANSI(read.Text)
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
	guard, ok := t.d.Locks.TryLockBot(ports.BotID(run.BotID))
	if !ok {
		if expected != nil {
			return false, errPermissionBusy
		}
		t.resetMenuClearCount(key)
		return true, nil
	}
	defer guard.Unlock()
	fence := client.Fence()
	var changed bool
	current, err := t.d.Host.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		var e error
		changed, e = t.menuUnderFence(ctx, run, key, st, fence, open, expected, at)
		return e
	})
	if err != nil {
		return false, err
	}
	if !current {
		t.resetMenuClearCount(key)
		changed = false
	}
	if changed {
		t.d.Host.BotStatusChanged(ctx, ports.BotID(run.BotID))
	}
	return true, nil
}

func (t *Tracker) menuUnderFence(ctx context.Context, run db.Run, key string, st stamp, fence ports.HostFence, open bool, expected *string, at *time.Time) (bool, error) {
	var host string
	var fresh *db.Run
	if err := t.d.Store.Read(func(q db.CoreConn) (err error) {
		if host, err = db.BotHost(ctx, q, run.BotID); err != nil {
			return err
		}
		fresh, err = db.Fetch[db.Run](ctx, q, run.ID)
		return err
	}); err != nil {
		return false, err
	}
	if host != string(fence.HostID) || fresh == nil {
		t.resetMenuClearCount(key)
		return false, nil
	}
	if ok, err := t.matches(ctx, st, *fresh); err != nil || !ok {
		if err == nil {
			t.resetMenuClearCount(key)
		}
		return false, err
	}
	if at != nil {
		d := t.d.Clock.Now().Sub(*at)
		if d < 0 {
			d = -d
		}
		if int64(d.Seconds()) > menuMaxAgeSecs {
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
		same := fresh.AgentStatus == "blocked" && eqp(fresh.AgentStatusSince, prior.since) && prior.authority.SameAuthority(fence)
		if same {
			ok, err := t.matches(ctx, prior.stamp, *fresh)
			if err != nil {
				return false, err
			}
			same = ok
		}
		if !same {
			t.forget(key, prior)
			if expected == nil || fresh.AgentStatus == "blocked" {
				return false, nil
			}
			hasPrior = false
		}
	}
	if open {
		return t.blockOnMenu(ctx, *fresh, key, st, fence, hasPrior, expected, at)
	}
	if !hasPrior {
		return false, nil
	}
	return t.releaseMenu(ctx, *fresh, key, prior, fence)
}

func (t *Tracker) blockOnMenu(ctx context.Context, fresh db.Run, key string, st stamp, fence ports.HostFence, hasPrior bool, expected *string, at *time.Time) (bool, error) {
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
	if t.beforeMenuCAS != nil {
		t.beforeMenuCAS(fresh.ID)
	}
	var atArg any
	if at != nil {
		atArg = at.UTC().Format(time.RFC3339Nano)
	}
	strict := int64(0)
	if expected != nil {
		strict = 1
	}
	var applied bool
	var since *string
	err = t.d.Store.Write(ctx, func(q db.CoreConn) error {
		r, err := q.ExecContext(ctx, sqlMenuBlock, fresh.ID, fresh.AgentStatus, fresh.AgentStatusSince,
			st.run.PaneID, st.run.HerdrSession, st.run.NativeSessionID, st.run.TerminalID, st.host, st.generation,
			atArg, atArg, string(fence.HostID), *turn, *turn, strict, db.IsoIn(-1800))
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		applied = n == 1
		if !applied {
			return nil
		}
		rows, err := q.QueryContext(ctx, sqlMenuSince, fresh.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&since); err != nil {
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

func (t *Tracker) releaseMenu(ctx context.Context, fresh db.Run, key string, prior owner, fence ports.HostFence) (bool, error) {
	turn, count := splitCount(prior.turn)
	var latest *string
	if err := t.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlMenuLatestID, fresh.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&latest)
		}
		return rows.Err()
	}); err != nil {
		return false, err
	}
	if latest == nil || *latest != turn {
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
	applied, err := t.exec(ctx, sqlMenuRelease, fresh.ID, prior.since, prior.stamp.run.PaneID, prior.stamp.run.HerdrSession,
		prior.stamp.run.NativeSessionID, prior.stamp.run.TerminalID, prior.stamp.host, prior.stamp.generation, string(fence.HostID), turn)
	if err != nil {
		return false, err
	}
	if applied {
		t.forget(key, prior)
	}
	return applied, nil
}
