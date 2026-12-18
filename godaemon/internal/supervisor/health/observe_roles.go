package health

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func observeRoles(ctx context.Context, s *db.CoreStore, src ObserveSources, out *[]Observation, p *Probed) {
	for _, role := range []store.Role{store.RoleResponder, store.RolePatrol} {
		rec, err := store.RecordRole(ctx, s, role)
		if err != nil {
			p.Failed = append(p.Failed, KindRoleUnavailable)
			continue
		}
		if rec.BotID == nil {
			continue
		}
		fault := RoleFaultView{}
		if src.RoleFault != nil {
			fault = src.RoleFault(role)
		}
		reason := fault.Reason
		if rec.Status == "needs_login" {
			r := ReasonNeedsLogin
			reason = &r
		}
		if reason == nil {
			if fault.ProbeFailed {
				p.Failed = append(p.Failed, KindRoleUnavailable)
			}
			continue
		}
		stuckAtLogin := *reason == ReasonNeedsLogin
		severity, action := "degraded", actionNotifyStall
		if stuckAtLogin {
			severity, action = "critical", actionLogin
		}
		since := fault.Since
		if since == nil {
			since = rec.WaitingSince
		}
		*out = append(*out, Observation{Kind: KindRoleUnavailable, Resource: role.AsStr(), Severity: severity,
			Detail: encodeDetail(map[string]any{
				"role":            role.AsStr(),
				"reason":          *reason,
				"bot_id":          rec.BotID,
				"since":           since,
				"notify_failures": fault.FailedTurns,
				"detail":          rec.StatusDetail,
				"action":          action,
			})})
	}
}

func observeResponderUndelivered(ctx context.Context, s *db.CoreStore, out *[]Observation, p *Probed) {
	var rows []probeInbox
	err := s.Read(func(q db.CoreConn) error {
		var err error
		rows, err = responderUndeliveredProbe(ctx, q, responderUndeliveredAttempts)
		return err
	})
	if err != nil {
		p.Failed = append(p.Failed, KindResponderUndeliverable)
		return
	}
	if len(rows) == 0 {
		return
	}
	worst := maxByNotifyAttempts(rows)
	*out = append(*out, Observation{Kind: KindResponderUndeliverable, Resource: ResourceResponder, Severity: "critical",
		Detail: encodeDetail(map[string]any{
			"events":            len(rows),
			"oldest_event_id":   rows[0].ID,
			"oldest_created_at": rows[0].CreatedAt,
			"max_attempts":      worst.NotifyAttempts,
			"last_error":        worst.NotifyError,
		})})
}

func observeStalledApprovals(ctx context.Context, s *db.CoreStore, src ObserveSources, out *[]Observation, p *Probed, t Thresholds) {
	var stalled []stalledApproval
	err := s.Read(func(q db.CoreConn) error {
		var err error
		stalled, err = stalledApprovalsProbe(ctx, q, t.ApprovalStalledSecs, src.Now)
		return err
	})
	if err != nil {
		p.Failed = append(p.Failed, KindApprovalStalled)
		return
	}
	for _, a := range stalled {
		*out = append(*out, Observation{Kind: KindApprovalStalled, Resource: a.ID, Severity: "critical",
			Detail: encodeDetail(map[string]any{
				"approval_id":  a.ID,
				"waiting_secs": a.WaitSecs,
				"requester":    a.Requester,
				"action":       "agm approval list 看它等什麼，再 agm approval decide",
			})})
	}
}

func observeGuardPending(ctx context.Context, s *db.CoreStore, src ObserveSources, out *[]Observation, p *Probed) {
	for _, g := range src.GuardPending {
		state := "running"
		_ = s.Read(func(q db.CoreConn) error {
			r, err := q.QueryContext(ctx, "SELECT state FROM runs WHERE id=?", g.RunID)
			if err != nil {
				return nil
			}
			defer r.Close()
			if r.Next() {
				var st string
				if r.Scan(db.StrictDests(&st)...) == nil {
					state = st
				}
				return nil
			}
			return r.Err()
		})
		if state != "running" {
			continue
		}
		*out = append(*out, Observation{Kind: KindRemoteGuardPending, Resource: g.Host + "/" + g.BotID, Severity: "degraded",
			Detail: encodeDetail(map[string]any{
				"host":    g.Host,
				"bot_id":  g.BotID,
				"bot":     g.BotName,
				"kind":    g.Kind,
				"run_id":  g.RunID,
				"message": "守門設定待重啟套用",
				"action":  "kill-guard.sh 已即時更新，但這顆 bot 的 CLI 啟動時載入的 hook 設定是舊版（執行中不會重載）；方便時重啟這顆 bot",
			})})
	}
}

func holdGuardPending(ctx context.Context, s *db.CoreStore, src ObserveSources, k Key) bool {
	if k.Kind != KindRemoteGuardPending || src.GuardReported == nil {
		return false
	}
	host, botID, ok := strings.Cut(k.Resource, "/")
	if !ok || src.GuardReported(host) {
		return false
	}
	running := false
	err := s.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, "SELECT 1 FROM runs WHERE bot_id=? AND state='running' LIMIT 1", botID)
		if err != nil {
			return err
		}
		defer r.Close()
		running = r.Next()
		return r.Err()
	})
	return err != nil || running
}
