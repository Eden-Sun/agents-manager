package idlesleep

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const retireLegacySleepMarkersSQL = `DELETE FROM bot_sleeps AS s WHERE EXISTS (
             SELECT 1 FROM runs r JOIN hook_events e ON e.bot_id=r.bot_id
             WHERE r.bot_id=s.bot_id AND julianday(r.started_at)>julianday(s.slept_at)
             AND e.provider='claude' AND CASE WHEN json_valid(e.body_json) THEN
             json_extract(e.body_json,'$.run_id')=r.id
             AND json_extract(e.body_json,'$.payload.hook_event_name')='SessionStart'
             AND json_extract(e.body_json,'$.payload.session_id')=r.native_session_id
             AND NULLIF(trim(r.native_session_id),'') IS NOT NULL
             AND COALESCE(json_extract(e.body_json,'$.payload.agent_id'),'')=''
             AND COALESCE(json_extract(e.body_json,'$.payload.agent_type'),'')=''
             AND COALESCE(json_extract(e.body_json,'$.truncated'),0)=0 END)`

const legacyMarkersRetired = "retire-legacy-sleep-markers-v1"

func RetireLegacySleepMarkers(ctx context.Context, s *db.CoreStore) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		first, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO release_triage_migrations (name) VALUES (?)", legacyMarkersRetired)
		if err != nil {
			return err
		}
		if n, err := first.RowsAffected(); err != nil || n == 0 {
			return err
		}
		_, err = q.ExecContext(ctx, retireLegacySleepMarkersSQL)
		return err
	})
}
