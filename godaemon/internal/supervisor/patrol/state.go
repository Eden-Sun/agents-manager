package patrol

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/idlesleep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const queuedTurnsSQL = `SELECT COUNT(*) FROM turns WHERE conversation_id=(SELECT id FROM conversations WHERE bot_id=?)
               AND status='queued'`

func is(p *string, id string) bool { return p != nil && *p == id }

func (s *Service) queuedTurns(ctx context.Context, botID string) (int64, error) {
	var n int64
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, queuedTurnsSQL, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&n)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return 0, up(err)
	}
	return n, nil
}

func (s *Service) SanitizedState(ctx context.Context) (map[string]any, error) {
	var projects []db.Project
	var bots []db.Bot
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		if projects, err = db.LiveProjects(ctx, q); err != nil {
			return err
		}
		bots, err = db.LiveBots(ctx, q)
		return err
	}); err != nil {
		return nil, up(err)
	}
	sup, err := store.GetOrInit(ctx, s.d.Store)
	if err != nil {
		return nil, up(err)
	}
	responderRow, err := store.GetRole(ctx, s.d.Store, store.RoleResponder)
	if err != nil {
		return nil, up(err)
	}
	hosts := make(map[string]string, len(projects))
	connected := map[string]bool{}
	for _, p := range projects {
		hosts[p.ID] = p.Host
		if _, seen := connected[p.Host]; seen {
			continue
		}
		if connected[p.Host], err = s.d.HostConnected(ctx, p.Host); err != nil {
			return nil, err
		}
	}
	asleep := idlesleep.AllAsleep(ctx, s.d.Store)
	out := make([]any, 0, len(bots))
	for _, b := range bots {
		run, err := s.activeRun(ctx, b.ID)
		if err != nil {
			return nil, err
		}
		queued, err := s.queuedTurns(ctx, b.ID)
		if err != nil {
			return nil, err
		}
		lamp, err := s.d.Lamp(ctx, b.ID, run)
		if err != nil {
			return nil, err
		}
		var host, hostConnected, role, sleeping any
		if h, ok := hosts[b.ProjectID]; ok {
			host, hostConnected = h, connected[h]
		}
		switch {
		case is(sup.BotID, b.ID):
			role = store.RolePatrol.AsStr()
		case is(responderRow.BotID, b.ID):
			role = store.RoleResponder.AsStr()
		}
		if marker, ok := asleep[b.ID]; ok {
			if v := idlesleep.AsleepJSON(&marker, run); v != nil {
				sleeping = v
			}
		}
		out = append(out, map[string]any{
			"id":              b.ID,
			"project_id":      b.ProjectID,
			"name":            b.Name,
			"kind":            b.Kind,
			"model":           opt(b.Model),
			"effort":          opt(b.Effort),
			"identity":        opt(b.Identity),
			"managed_by":      b.ManagedBy,
			"parent_bot_id":   opt(b.ParentBotID),
			"is_supervisor":   role != nil,
			"supervisor_role": role,
			"cwd":             opt(b.Cwd),
			"host":            host,
			"host_connected":  hostConnected,
			"lamp":            lamp,
			"queued_turns":    queued,
			"asleep":          sleeping,
			"run":             runJSON(run),
		})
	}
	projectsOut := make([]any, 0, len(projects))
	for _, p := range projects {
		projectsOut = append(projectsOut, map[string]any{"id": p.ID, "label": p.Label, "path": p.Path, "host": p.Host})
	}
	open, err := s.unsettled(ctx)
	if err != nil {
		return nil, err
	}
	inbox, err := store.PendingInbox(ctx, s.d.Store)
	if err != nil {
		return nil, up(err)
	}
	pending := make([]any, 0, len(inbox))
	for _, e := range inbox {
		pending = append(pending, InboxEventJSON(e))
	}
	incidents, err := health.OpenIncidents(ctx, s.d.Store)
	if err != nil {
		return nil, up(err)
	}
	incidentsOut := make([]any, 0, len(incidents))
	for _, i := range incidents {
		incidentsOut = append(incidentsOut, i.ToJSON())
	}
	return map[string]any{
		"supervisor_id":    store.SupervisorID,
		"projects":         projectsOut,
		"bots":             out,
		"open_assignments": assignmentsJSON(open),
		"pending_inbox":    pending,
		"open_incidents":   incidentsOut,
	}, nil
}

func runJSON(r *db.Run) any {
	if r == nil {
		return nil
	}
	return map[string]any{
		"id":                       r.ID,
		"state":                    r.State,
		"agent_status":             r.AgentStatus,
		"agent_title":              opt(r.AgentTitle),
		"native_session_id":        opt(r.NativeSessionID),
		"adopted":                  r.Adopted,
		"terminal_id":              opt(r.TerminalID),
		"identity_recovery_reason": opt(lcaux.IdentityRecoveryReason(r.Adopted, r.NativeSessionID, r.TerminalID)),
		"runtime_model":            opt(r.RuntimeModel),
		"runtime_effort":           opt(r.RuntimeEffort),
		"pane_id":                  opt(r.PaneID),
		"started_at":               r.StartedAt,
	}
}

func InboxEventJSON(e store.InboxRow) map[string]any {
	payload, err := serdejson.DecodeAny(e.PayloadJSON)
	if err != nil {
		payload = map[string]any{}
	}
	var wake any
	if e.Wake != nil {
		wake = *e.Wake != 0
	}
	return map[string]any{
		"id":            e.ID,
		"event_key":     e.EventKey,
		"assignment_id": opt(e.AssignmentID),
		"bot_id":        opt(e.BotID),
		"turn_id":       opt(e.TurnID),
		"kind":          e.Kind,
		"payload":       payload,
		"state":         e.State,
		"notify": map[string]any{
			"turn_id":      opt(e.NotifyTurnID),
			"delivery":     opt(e.NotifyDelivery),
			"attempts":     e.NotifyAttempts,
			"next_at":      opt(e.NotifyNextAt),
			"error":        opt(e.NotifyError),
			"delivered_at": opt(e.DeliveredAt),
		},
		"role":        opt(e.Role),
		"wake":        wake,
		"claimed_by":  opt(e.ClaimedBy),
		"acked_by":    opt(e.AckedBy),
		"merged_into": opt(e.MergedInto),
		"created_at":  e.CreatedAt,
		"updated_at":  e.UpdatedAt,
	}
}
