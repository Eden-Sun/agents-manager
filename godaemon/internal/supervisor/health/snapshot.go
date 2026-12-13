package health

import (
	"context"
	"encoding/json"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type BotCounts struct {
	Total   int64
	Running int64
	Busy    int64
	Stopped int64
}

type SnapshotSources struct {
	Now             string
	DataDir         string
	DaemonConnected bool
	Supervisor      map[string]any
	Hosts           []HostLink
	Quota           any
	DueActions      any
	ReleaseTriage   any
	Timing          any
	BackgroundStuck func(botID, runID string) (map[string]any, bool)
}

type SnapshotInput struct {
	Now             string
	DaemonConnected bool
	Supervisor      map[string]any
	System          map[string]any
	Bots            BotCounts
	BackgroundStuck []map[string]any
	APIBotsStuck    []map[string]any
	Hosts           []HostLink
	Counts          SnapshotCounts
	Quota           any
	DueActions      any
	ReleaseTriage   any
	Timing          any
}

func stringOr(m map[string]any, key, def string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return def
}

func wakePendingCount(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i
		}
		if f, err := n.Float64(); err == nil {
			return int64(f)
		}
	}
	return 0
}

func BuildSnapshot(in SnapshotInput) map[string]any {
	supervisorStatus := stringOr(in.Supervisor, "status", "unknown")
	managerSeverity := "healthy"
	switch {
	case supervisorStatus == "failed" || supervisorStatus == "waiting_quota":
		managerSeverity = "critical"
	case supervisorStatus == "not_configured" || supervisorStatus == "stopped" || !in.DaemonConnected:
		managerSeverity = "degraded"
	}
	responder, _ := in.Supervisor["responder"].(map[string]any)
	responderStatus := stringOr(responder, "status", "not_configured")
	view := ResponderView{Status: responderStatus}
	if r, ok := responder["unavailable_reason"].(string); ok {
		view.Reason = &r
	}
	view.WakePending = wakePendingCount(responder["wake_pending"])
	if d, ok := responder["desired_running"].(bool); ok {
		view.DesiredRunning = d
	}
	responderSeverity := ResponderSeverity(view)
	systemSeverity := stringOr(in.System, "status", "unknown")
	core := Worst(managerSeverity, systemSeverity)
	severity := Worst(core, responderSeverity)

	bg := in.BackgroundStuck
	if bg == nil {
		bg = []map[string]any{}
	}
	api := in.APIBotsStuck
	if api == nil {
		api = []map[string]any{}
	}
	disconnected := 0
	for _, h := range in.Hosts {
		if !h.Connected {
			disconnected++
		}
	}
	return map[string]any{
		"status":     severity,
		"checked_at": in.Now,
		"manager_health": map[string]any{
			"status":            managerSeverity,
			"supervisor_status": supervisorStatus,
			"daemon_connected":  in.DaemonConnected,
		},
		"system_health": in.System,
		"responder_health": map[string]any{
			"status":             responderSeverity,
			"responder_status":   responderStatus,
			"unavailable_reason": responder["unavailable_reason"],
			"inbox_open":         responder["inbox_open"],
			"wake_pending":       responder["wake_pending"],
			"retry_at":           nestedValue(responder, "stats", "notify_next_at"),
		},
		"daemon":              map[string]any{"connected": in.DaemonConnected},
		"supervisor":          in.Supervisor,
		"bots":                map[string]any{"total": in.Bots.Total, "running": in.Bots.Running, "busy": in.Bots.Busy, "stopped": in.Bots.Stopped},
		"background_stuck":    bg,
		"api_bots_stuck":      api,
		"quota":               in.Quota,
		"due_actions":         in.DueActions,
		"pending_assignments": in.Counts.PendingAssignments,
		"awaiting_review":     in.Counts.AwaitingReview,
		"inbox_open":          in.Counts.InboxOpen,
		"hosts":               map[string]any{"total": len(in.Hosts), "disconnected": disconnected},
		"release_triage":      in.ReleaseTriage,
		"timing":              in.Timing,
	}
}

func nestedValue(m map[string]any, keys ...string) any {
	cur := any(m)
	for _, k := range keys {
		next, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = next[k]
	}
	return cur
}

type liveBotRun struct {
	BotID string
	RunID string
}

func LoadBotCounts(ctx context.Context, s *db.CoreStore) (BotCounts, []liveBotRun, error) {
	var c BotCounts
	agentByBot := map[string]string{}
	runByBot := map[string]string{}
	liveIDs := []string{}
	err := s.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, "SELECT id FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at")
		if err != nil {
			return err
		}
		for r.Next() {
			var id string
			if err := r.Scan(db.StrictDests(&id)...); err != nil {
				r.Close()
				return err
			}
			liveIDs = append(liveIDs, id)
		}
		if err := r.Err(); err != nil {
			r.Close()
			return err
		}
		r.Close()
		r, err = q.QueryContext(ctx, "SELECT id, bot_id, agent_status FROM runs WHERE state IN ('starting','running','stopping')")
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var runID, botID, agent string
			if err := r.Scan(db.StrictDests(&runID, &botID, &agent)...); err != nil {
				return err
			}
			if _, seen := runByBot[botID]; !seen {
				runByBot[botID] = runID
				agentByBot[botID] = agent
			}
		}
		return r.Err()
	})
	if err != nil {
		return c, nil, err
	}
	c.Total = int64(len(liveIDs))
	var live []liveBotRun
	for _, id := range liveIDs {
		runID, ok := runByBot[id]
		if !ok {
			c.Stopped++
			continue
		}
		c.Running++
		if agent := agentByBot[id]; agent == "working" || agent == "blocked" {
			c.Busy++
		}
		live = append(live, liveBotRun{BotID: id, RunID: runID})
	}
	return c, live, nil
}

func Snapshot(ctx context.Context, s *db.CoreStore, src SnapshotSources) (map[string]any, error) {
	counts, live, err := LoadBotCounts(ctx, s)
	if err != nil {
		return nil, err
	}
	var bg []map[string]any
	if src.BackgroundStuck != nil {
		for _, pair := range live {
			if entry, ok := src.BackgroundStuck(pair.BotID, pair.RunID); ok {
				bg = append(bg, entry)
			}
		}
	}
	system := SystemHealth(ctx, s, src.DataDir)
	counted, err := LoadSnapshotCounts(ctx, s)
	if err != nil {
		return nil, err
	}
	stuck, err := db.StuckClaudeAPIBotsInDB(ctx, s, db.IsoIn(-1920), db.IsoIn(-300))
	if err != nil {
		stuck = nil
	}
	api := make([]map[string]any, 0, len(stuck))
	for _, b := range stuck {
		api = append(api, map[string]any{"bot_id": b.BotID, "name": b.Name, "reason": b.Reason})
	}
	return BuildSnapshot(SnapshotInput{
		Now:             db.Now(),
		DaemonConnected: src.DaemonConnected,
		Supervisor:      src.Supervisor,
		System:          system,
		Bots:            counts,
		BackgroundStuck: bg,
		APIBotsStuck:    api,
		Hosts:           src.Hosts,
		Counts:          counted,
		Quota:           src.Quota,
		DueActions:      src.DueActions,
		ReleaseTriage:   src.ReleaseTriage,
		Timing:          src.Timing,
	}), nil
}
