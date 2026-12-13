package observed

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Report int

const (
	NoReceipt Report = iota
	ReportIdle
	ReportWorking
	ReportUnknown
)

func (t *Tracker) recentMainPrecompact(ctx context.Context, q db.CoreConn, run db.Run) (bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT COALESCE((
             SELECT json_extract(e.body_json,'$.payload.hook_event_name')='PreCompact' AS precompact
             FROM hook_events e WHERE e.bot_id=?1 AND e.provider='claude'
             AND julianday(e.received_at) BETWEEN julianday('now','-15 minutes') AND julianday('now')
             AND (json_extract(e.body_json,'$.run_id')=?2 OR (
                  NULLIF(json_extract(e.body_json,'$.run_id'),'') IS NULL
                  AND json_extract(e.body_json,'$.payload.session_id')=?3
                  AND julianday(e.received_at)>=julianday(?4)))
             AND (?3 IS NULL OR COALESCE(json_extract(e.body_json,'$.payload.session_id'),?3)=?3)
             AND COALESCE(json_extract(e.body_json,'$.payload.agent_id'),'')=''
             AND COALESCE(json_extract(e.body_json,'$.payload.agent_type'),'')=''
             AND COALESCE(json_extract(e.body_json,'$.truncated'),0)=0
             AND json_extract(e.body_json,'$.payload.hook_event_name') IN
                 ('PreCompact','PostCompact','SessionStart','SessionEnd','UserPromptSubmit',
                  'PreToolUse','PostToolUse','Stop','StopFailure')
             AND COALESCE(json_extract(e.body_json,'$.payload.stop_hook_active'),0)=0
             ORDER BY julianday(e.received_at) DESC, precompact LIMIT 1
         ),0)`, run.BotID, run.ID, run.NativeSessionID, run.StartedAt)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var v int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&v)...); err != nil {
			return false, err
		}
	}
	return v != 0, rows.Err()
}

func (t *Tracker) IdleReceiptState(ctx context.Context, q db.CoreConn, run db.Run) (Report, error) {
	rows, err := q.QueryContext(ctx, `SELECT (
              c.last_turn_id IS NOT (SELECT id FROM turns WHERE run_id=r.id ORDER BY created_at DESC,id DESC LIMIT 1)
              OR EXISTS(SELECT 1 FROM turns WHERE run_id=r.id AND status='in_flight')
              OR EXISTS(
                 SELECT 1 FROM hook_events e WHERE e.bot_id=r.bot_id AND e.provider='claude'
                 AND (e.rowid>c.hook_rowid OR e.received_at>c.idle_since)
                 AND (json_extract(e.body_json,'$.run_id')=r.id OR (
                      json_extract(e.body_json,'$.run_id') IS NULL AND
                      json_extract(e.body_json,'$.payload.session_id')=r.native_session_id))
                 AND json_extract(e.body_json,'$.payload.hook_event_name') IN ('UserPromptSubmit', 'PreToolUse', 'PostToolUse', 'SubagentStart')
                 AND COALESCE(json_extract(e.body_json,'$.payload.agent_id'),'')=''
                 AND COALESCE(json_extract(e.body_json,'$.payload.agent_type'),'')=''
                 AND COALESCE(ltrim(json_extract(e.body_json,'$.payload.prompt')),'') NOT GLOB '[/!]*'
                 AND COALESCE(json_extract(e.body_json,'$.truncated'),0)=0)
         )
         FROM claude_idle_receipts c JOIN runs r ON r.id=c.run_id
         WHERE r.id=? AND r.agent_status_since IS ? AND r.state='running' AND r.agent_status='idle' AND r.ended_at IS NULL
         AND r.agent_status_since=c.idle_since AND r.pane_id=c.pane_id AND r.herdr_session IS c.herdr_session
         AND r.native_session_id IS c.native_session_id AND r.terminal_id IS c.terminal_id
         AND r.host IS c.host AND r.host_generation IS c.host_generation`, run.ID, run.AgentStatusSince)
	if err != nil {
		return NoReceipt, err
	}
	var activity *int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&activity)...); err != nil {
			rows.Close()
			return NoReceipt, err
		}
	} else if err := rows.Err(); err != nil {
		rows.Close()
		return NoReceipt, err
	} else {
		rows.Close()
		return NoReceipt, nil
	}
	rows.Close()
	switch {
	case activity != nil && *activity != 0:
		return ReportWorking, nil
	}
	recent, err := t.recentMainPrecompact(ctx, q, run)
	if err != nil {
		return NoReceipt, err
	}
	if recent {
		return ReportUnknown, nil
	}
	return ReportIdle, nil
}

func (t *Tracker) ClaudeWorkingReport(ctx context.Context, run db.Run) (Report, error) {
	if run.State != "running" || run.AgentStatus != "idle" {
		return NoReceipt, nil
	}
	state := func() (Report, error) {
		var r Report
		err := t.d.Store.Read(func(q db.CoreConn) (err error) {
			r, err = t.IdleReceiptState(ctx, q, run)
			return err
		})
		return r, err
	}
	receipt, err := state()
	if err != nil || receipt != ReportIdle {
		return receipt, err
	}
	if run.PaneID == nil {
		return ReportUnknown, nil
	}
	client, err := t.d.Host.ClientFor(ctx, run)
	if err != nil {
		return ReportUnknown, nil
	}
	var screen *string
	if read, err := client.Read(ctx, *run.PaneID, "recent_unwrapped", 160); err == nil {
		screen = &read.Text
	}
	var background *uint32
	if n, ok := t.d.Host.KnownBackgroundJobs(run.ID); ok {
		background = &n
	}
	evidence := t.ClaudeIdleEvidence(run.ID, screen, background)
	out := ReportUnknown
	var stateErr error
	current, err := t.d.Host.RunIfCurrent(ctx, client.Fence(), func(ctx context.Context) error {
		r, err := state()
		if err != nil {
			stateErr = err
			return err
		}
		switch r {
		case NoReceipt:
			out = ReportUnknown
		case ReportIdle:
			switch evidence {
			case EvidenceIdle:
				out = ReportIdle
			case EvidenceWorking:
				out = ReportWorking
			case EvidenceUnknown:
				out = ReportUnknown
			}
		case ReportWorking, ReportUnknown:
			out = r
		}
		return nil
	})
	if err != nil {
		return NoReceipt, err
	}
	if !current {
		return ReportUnknown, nil
	}
	return out, stateErr
}
