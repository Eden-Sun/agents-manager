package observed

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func (t *Tracker) workingSince(ctx context.Context, run db.Run) (*string, error) {
	if run.AgentStatusSince != nil {
		return run.AgentStatusSince, nil
	}
	if run.Adopted == 0 {
		return nil, nil
	}
	started, ok := rstime.ParseRFC3339(run.StartedAt)
	if !ok {
		return nil, nil
	}
	since := started.ISOMillis()
	changed, err := t.exec(ctx, `UPDATE runs SET agent_status_since=? WHERE id=? AND adopted<>0 AND started_at=?
         AND state='running' AND ended_at IS NULL AND agent_status='working' AND agent_status_since IS NULL
         AND pane_id IS ? AND herdr_session IS ? AND native_session_id IS ? AND terminal_id IS ?`,
		since, run.ID, run.StartedAt, run.PaneID, run.HerdrSession, run.NativeSessionID, run.TerminalID)
	if err != nil || !changed {
		return nil, err
	}
	return &since, nil
}

type lastTurn struct {
	id          string
	status      string
	completedAt *string
	nativeTurn  *string
	interrupted bool
}

func (t *Tracker) lastTurn(ctx context.Context, run string) (*lastTurn, error) {
	var out *lastTurn
	err := t.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT t.id,t.status,t.completed_at,t.native_turn_id,
             EXISTS(SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.role='system' AND m.content=?)
         FROM turns t WHERE t.run_id=? ORDER BY t.created_at DESC,t.id DESC LIMIT 1`, t.d.Interrupt, run)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var l lastTurn
		var interrupted int64
		if err := rows.Scan(db.StrictDests(&l.id, &l.status, &l.completedAt, &l.nativeTurn, &interrupted)...); err != nil {
			return err
		}
		l.interrupted = interrupted != 0
		out = &l
		return nil
	})
	return out, err
}

func (t *Tracker) resumedNoTurn(ctx context.Context, run db.Run) (bool, error) {
	var out bool
	err := t.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM hook_events e WHERE e.bot_id=? AND e.provider='claude'
			  AND json_extract(e.body_json,'$.run_id')=?
			  AND COALESCE(json_extract(e.body_json,'$.payload.hook_event_name'),'')='SessionStart'),
			EXISTS(SELECT 1 FROM hook_events e WHERE e.bot_id=? AND e.provider='claude'
			  AND json_extract(e.body_json,'$.run_id')=?
			  AND e.received_at > COALESCE((SELECT MIN(e2.received_at) FROM hook_events e2 WHERE e2.bot_id=? AND e2.provider='claude'
			    AND json_extract(e2.body_json,'$.run_id')=?
			    AND COALESCE(json_extract(e2.body_json,'$.payload.hook_event_name'),'')='SessionStart'),'')
			  AND COALESCE(json_extract(e.body_json,'$.payload.hook_event_name'),'') NOT IN ('SessionStart','StatusLine','Notification'))`,
			run.BotID, run.ID, run.BotID, run.ID, run.BotID, run.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var started, active int64
		if err := rows.Scan(db.StrictDests(&started, &active)...); err != nil {
			return err
		}
		out = started != 0 && active == 0
		return nil
	})
	return out, err
}

func (t *Tracker) SettleStaleWorking(ctx context.Context, run db.Run) (bool, error) {
	if run.State != "running" || run.EndedAt != nil || (run.AgentStatus != "working" && run.AgentStatus != "unknown") {
		t.forgetIdleSeen(run.ID)
		return false, nil
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return false, nil
	}
	pane := *run.PaneID
	if claude, err := t.isClaude(ctx, run.BotID); err != nil || !claude {
		return false, err
	}
	last, err := t.lastTurn(ctx, run.ID)
	if err != nil {
		return false, err
	}
	explicitEnd := last != nil && ((last.status == "completed" && last.nativeTurn != nil) || (last.status == "failed" && last.interrupted))
	resumed := false
	if last == nil {
		if resumed, err = t.resumedNoTurn(ctx, run); err != nil {
			return false, err
		}
	}
	turn, err := t.inFlight(ctx, run.ID)
	if err != nil || turn != nil {
		return false, err
	}
	var lastID *string
	if last != nil {
		lastID = &last.id
	}
	st, err := t.capture(ctx, run)
	if err != nil {
		return false, err
	}
	client, err := t.d.Host.ClientFor(ctx, run)
	if err != nil {
		return false, err
	}
	live, ok, err := client.AgentStatus(ctx, pane)
	if err != nil {
		return false, err
	}
	if !ok || (live != "idle" && live != "working") {
		return false, nil
	}
	var screen *string
	if read, err := client.Read(ctx, pane, "recent_unwrapped", 160); err == nil {
		screen = &read.Text
	}
	var background *uint32
	if n, ok := t.d.Host.KnownBackgroundJobs(run.ID); ok {
		background = &n
	}
	if t.ClaudeIdleEvidence(run.ID, screen, background) != EvidenceIdle {
		t.forgetIdleSeen(run.ID)
		return false, nil
	}
	fast := explicitEnd || resumed || t.doneRowAbovePrompt(screen)
	emptyPrompt := t.emptyComposerAbovePrompt(screen)
	window := staleWorkingAfterSecs
	if fast {
		window = staleAfterExplicitEndSecs
	}
	cutoff := db.IsoIn(-window)
	since, err := t.workingSince(ctx, run)
	if err != nil || since == nil || !(*since < cutoff) {
		return false, err
	}
	if last != nil {
		switch last.status {
		case "completed", "completed_fallback", "failed":
		default:
			return false, nil
		}
		if last.completedAt == nil || !(*last.completedAt < cutoff) {
			return false, nil
		}
	}
	if fast && !t.idleSeenBefore(run.ID, *since) {
		return false, nil
	}
	if !fast && emptyPrompt && !(background != nil && *background == 0) && !t.idleSeenBefore(run.ID, *since) {
		return false, nil
	}
	guard, ok := t.d.Locks.TryLockBot(run.BotID)
	if !ok {
		return false, nil
	}
	defer guard.Unlock()
	fence := client.Fence()
	changed := false
	current, err := t.d.Host.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		return t.d.Store.Write(ctx, func(q db.CoreConn) error {
			recent, err := t.recentMainPrecompact(ctx, q, run)
			if err != nil || recent {
				return err
			}
			res, err := q.ExecContext(ctx, `UPDATE runs SET agent_status='idle' WHERE id=? AND state='running' AND ended_at IS NULL
             AND agent_status IN ('working','unknown') AND agent_status_since=? AND pane_id IS ? AND herdr_session IS ?
             AND native_session_id IS ? AND terminal_id IS ? AND host IS ? AND host_generation IS ?
             AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id
                        WHERE b.id=runs.bot_id AND b.kind IN ('claude','muse-claude') AND b.deleted_at IS NULL AND p.host=?)
             AND ? IS (SELECT id FROM turns WHERE run_id=runs.id ORDER BY created_at DESC,id DESC LIMIT 1)
             AND NOT EXISTS(SELECT 1 FROM turns WHERE run_id=runs.id AND
                 (status='in_flight' OR completed_at>=?))
             AND NOT EXISTS(SELECT 1 FROM hook_events e WHERE e.bot_id=runs.bot_id AND e.provider='claude'
                 AND (e.received_at>=? OR e.processed_at>=?)
                 AND (json_extract(e.body_json,'$.run_id') IS NULL OR json_extract(e.body_json,'$.run_id')=runs.id)
                 AND COALESCE(json_extract(e.body_json,'$.payload.hook_event_name'),'')
                     NOT IN ('SessionStart', 'StatusLine', 'Notification'))`,
				run.ID, *since, st.run.PaneID, st.run.HerdrSession, st.run.NativeSessionID, st.run.TerminalID,
				st.host, st.generation, fence.HostID, lastID, cutoff, cutoff, cutoff)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				return err
			}
			if _, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO claude_idle_receipts
                (run_id,idle_since,pane_id,herdr_session,native_session_id,terminal_id,host,host_generation,last_turn_id,hook_rowid)
             SELECT r.id,r.agent_status_since,r.pane_id,r.herdr_session,r.native_session_id,r.terminal_id,r.host,r.host_generation,?,
                COALESCE((SELECT MAX(rowid) FROM hook_events WHERE bot_id=r.bot_id),0)
             FROM runs r WHERE r.id=?`, lastID, run.ID); err != nil {
				return err
			}
			changed = true
			return nil
		})
	})
	if err != nil {
		return false, err
	}
	changed = changed && current
	if changed {
		slog.Warn("run status settled to idle after its turn ended and the pane is idle", "run", run.ID, "from", run.AgentStatus, "status_since", *since)
		t.drop(run.ID)
		t.d.Host.BotStatusChanged(ctx, run.BotID)
		t.d.Host.ScheduleFlushQueued(run.BotID)
	}
	return changed, nil
}
