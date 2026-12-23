package updatechain

import (
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type installState int

const (
	installRunning installState = iota + 1
	installDone
	installFailed
)

type memberState struct {
	Member
	state   installState
	failure any
}

type snapshot struct {
	status    string
	startedAt string
	members   []memberState
	pending   []InstallIn
	rejected  []any
}

func (s *snapshot) failures() []any {
	out := slices.Clone(s.rejected)
	for _, m := range s.members {
		if m.state == installFailed {
			out = append(out, m.failure)
		}
	}
	return out
}

func (s *snapshot) has(state installState) bool {
	return slices.ContainsFunc(s.members, func(m memberState) bool { return m.state == state })
}

func (s *snapshot) on(host string, state installState) bool {
	return slices.ContainsFunc(s.members, func(m memberState) bool { return m.Host == host && m.state == state })
}

func (s *snapshot) done() []Member {
	out := []Member{}
	for _, m := range s.members {
		if m.state == installDone {
			out = append(out, m.Member)
		}
	}
	return out
}

func (s *snapshot) plainMembers() []Member {
	out := make([]Member, 0, len(s.members))
	for _, m := range s.members {
		out = append(out, m.Member)
	}
	return out
}

func orEmpty(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func failureRow(host, kind string, reason, why any) map[string]any {
	return map[string]any{"host": host, "kind": kind, "reason": reason, "error": why}
}

func stateOf(host, kind string, status, result *string) (installState, any) {
	if status == nil {
		return installFailed, failureRow(host, kind, "missing", "安裝紀錄不見了")
	}
	switch *status {
	case "running":
		return installRunning, nil
	case "done":
		return installDone, nil
	}
	var r map[string]any
	if result != nil {
		if v, err := serdejson.DecodeAny(*result); err == nil {
			r, _ = v.(map[string]any)
		}
	}
	return installFailed, failureRow(host, kind, r["reason"], r["error"])
}

func (s *Service) snapshot(ctx context.Context, chainID string) (*snapshot, error) {
	var out *snapshot
	err := s.d.Store.Read(func(q db.CoreConn) error {
		out = nil
		if err := query(ctx, q, "SELECT status, pending, rejected, started_at FROM cli_update_chains WHERE id = ?", []any{chainID},
			func(r *sql.Rows) error {
				got := &snapshot{}
				var pending, rejected string
				if err := r.Scan(db.StrictDests(&got.status, &pending, &rejected, &got.startedAt)...); err != nil {
					return err
				}
				if serdejson.UnmarshalString(pending, &got.pending) != nil {
					got.pending = nil
				}
				if serdejson.UnmarshalString(rejected, &got.rejected) != nil {
					got.rejected = nil
				}
				out = got
				return nil
			}); err != nil || out == nil {
			return err
		}
		return query(ctx, q, `SELECT m.update_id, u.host, u.kind, u.status, u.result FROM cli_update_chain_members m
         LEFT JOIN cli_updates u ON u.id = m.update_id WHERE m.chain_id = ? ORDER BY u.started_at, m.update_id`, []any{chainID},
			func(r *sql.Rows) error {
				var id string
				var host, kind, status, result *string
				if err := r.Scan(db.StrictDests(&id, &host, &kind, &status, &result)...); err != nil {
					return err
				}
				m := memberState{Member: Member{UpdateID: id, Host: orEmpty(host), Kind: orEmpty(kind)}}
				m.state, m.failure = stateOf(m.Host, m.Kind, status, result)
				out.members = append(out.members, m)
				return nil
			})
	})
	return out, err
}

func (s *Service) saveQueue(ctx context.Context, chainID string, snap *snapshot) bool {
	pending, rejected := snap.pending, snap.rejected
	if pending == nil {
		pending = []InstallIn{}
	}
	if rejected == nil {
		rejected = []any{}
	}
	return s.exec(ctx, "UPDATE cli_update_chains SET members = ?, pending = ?, rejected = ?, updated_at = ? WHERE id = ?",
		encode(snap.plainMembers(), "[]"), encode(pending, "[]"), encode(rejected, "[]"), db.Now(), chainID) == nil
}

func (s *Service) startNext(ctx context.Context, chainID string, snap *snapshot) bool {
	idx := slices.IndexFunc(snap.pending, func(p InstallIn) bool {
		return !snap.on(p.Host, installRunning) && snap.on(p.Host, installDone)
	})
	if idx < 0 {
		return false
	}
	p := snap.pending[idx]
	snap.pending = slices.Delete(snap.pending, idx, idx+1)
	if slices.ContainsFunc(snap.members, func(m memberState) bool { return m.Host == p.Host && m.Kind == p.Kind }) {
		return s.saveQueue(ctx, chainID, snap)
	}
	m, err := s.startInstall(ctx, http.Header{}, p, chainID)
	if ctx.Err() != nil {
		return true
	}
	if err != nil {
		snap.rejected = append(snap.rejected, rejection(p, err))
	} else {
		snap.members = append(snap.members, memberState{Member: m, state: installRunning})
	}
	if !s.saveQueue(ctx, chainID, snap) {
		slog.Warn("could not record the update-chain queue; a restart will not reopen an install that is already a member", "chain_id", chainID)
	}
	s.emit(ctx, "update_chain_progress", map[string]any{"chain_id": chainID, "phase": "installing", "members": memberRows(snap.plainMembers())})
	return true
}

func (s *Service) finish(ctx context.Context, chainID string, ok bool, extra map[string]any) {
	v := map[string]any{"chain_id": chainID, "ok": ok}
	maps.Copy(v, extra)
	status := "failed"
	if ok {
		status = "done"
	}
	now := db.Now()
	if err := s.exec(ctx, "UPDATE cli_update_chains SET status = ?, result = ?, updated_at = ?, finished_at = ? WHERE id = ?",
		status, encode(v, "{}"), now, now, chainID); err != nil {
		if ctx.Err() != nil {
			return
		}
		slog.Warn("could not record the update-chain result", "chain_id", chainID, "error", err)
	}
	s.emit(ctx, "update_chain_done", v)
}

func notStarted(pending []InstallIn, why string) []any {
	out := make([]any, 0, len(pending))
	for _, p := range pending {
		out = append(out, failureRow(p.Host, p.Kind, "install_not_started", why))
	}
	return out
}

func (s *Service) waitInstalls(ctx context.Context, chainID string, limit time.Duration) (*snapshot, bool) {
	for ctx.Err() == nil {
		changed := s.d.Updates.Finished()
		snap, err := s.snapshot(ctx, chainID)
		if err != nil {
			await(ctx, changed, s.recheck)
			continue
		}
		if snap == nil || snap.status == "failed" || snap.status == "done" {
			return nil, false
		}
		if len(snap.members) == 0 {
			failed := append(append([]any{}, snap.rejected...), notStarted(snap.pending, "串接建立途中中斷，這一項沒有開始安裝")...)
			s.finish(ctx, chainID, false, map[string]any{"reason": "no_members", "failed": failed})
			return nil, false
		}
		if snap.status == "restarting" {
			return snap, false
		}
		if len(snap.failures()) == 0 && s.startNext(ctx, chainID, snap) {
			continue
		}
		if snap.has(installRunning) {
			left, bounded := untilLimit(snap.startedAt, limit)
			if bounded && left <= 0 {
				return snap, true
			}
			if !bounded || left > s.recheck {
				left = s.recheck
			}
			await(ctx, changed, left)
			continue
		}
		_ = s.exec(ctx, "UPDATE cli_update_chains SET status = 'restarting', updated_at = ? WHERE id = ? AND status = 'running'", db.Now(), chainID)
		return snap, false
	}
	return nil, false
}

func (s *Service) drive(ctx context.Context, chainID string, limit time.Duration) {
	snap, timedOut := s.waitInstalls(ctx, chainID, limit)
	if snap == nil || ctx.Err() != nil {
		return
	}
	failed := snap.failures()
	why := "前面的安裝沒有完成，這一項沒有開始"
	if timedOut {
		why = "串接超過時限，這一項沒有開始"
		for _, m := range snap.members {
			if m.state == installRunning {
				failed = append(failed, failureRow(m.Host, m.Kind, "chain_timeout", "安裝超過串接時限，還沒有結束"))
			}
		}
	}
	failed = append(failed, notStarted(snap.pending, why)...)
	done := snap.done()
	s.emit(ctx, "update_chain_progress", map[string]any{"chain_id": chainID, "phase": "restarting", "members": memberRows(done)})
	out := s.restartPhase(ctx, done)
	if ctx.Err() != nil {
		return
	}
	if len(failed) == 0 && !timedOut {
		s.finish(ctx, chainID, true, out)
		return
	}
	switch {
	case timedOut:
		out["reason"] = "chain_timeout"
	case snap.has(installFailed):
		out["reason"] = "install_failed"
	default:
		out["reason"] = "install_not_started"
	}
	out["failed"] = failed
	s.finish(ctx, chainID, false, out)
}

func untilLimit(startedAt string, limit time.Duration) (time.Duration, bool) {
	start, ok := rstime.ParseRFC3339(startedAt)
	return limit - time.Since(start.Instant), ok
}

func busy(c reconcile.Cand) bool {
	if !reconcile.IsCandidate(c) {
		return false
	}
	why, skipped := reconcile.SkipReason(c)
	if !skipped {
		return false
	}
	switch why.Code() {
	case reconcile.SkipWorking.Code(), reconcile.SkipBlocked.Code(), reconcile.SkipUnknownStatus.Code(),
		reconcile.SkipTurnInFlight.Code(), reconcile.SkipBackgroundJobs(0).Code():
		return true
	}
	return false
}

func (s *Service) restartPhase(ctx context.Context, members []Member) map[string]any {
	var scopes []reconcile.Scope
	for _, m := range members {
		if scope := (reconcile.Scope{Kind: m.Kind, Host: m.Host}); !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	plans, errs, scheduled := []any{}, []any{}, []string{}
	fail := func(scope reconcile.Scope, why string) {
		errs = append(errs, map[string]any{"host": scope.Host, "kind": scope.Kind, "error": why})
	}
	for _, scope := range scopes {
		fence, err := s.d.Hosts.Fence(ctx, scope.Host)
		if err != nil {
			fail(scope, err.Error())
			continue
		}
		if fence == nil {
			fail(scope, "主機已經不在設定裡")
			continue
		}
		if plan, err := s.d.Runner.Restart(ctx, scope, *fence); err != nil {
			fail(scope, err.Error())
		} else {
			plans = append(plans, plan)
		}
		cands, err := s.d.Bulk.Candidates(ctx, &scope)
		if err != nil {
			fail(scope, err.Error())
			continue
		}
		for _, c := range cands {
			if busy(c) {
				scheduled = append(scheduled, c.BotID)
			}
		}
	}
	if len(scheduled) > 0 && ctx.Err() == nil {
		if err := s.d.ScheduleIDs(ctx, scheduled); err != nil {
			errs = append(errs, map[string]any{"error": messageOf(err)})
		}
	}
	return map[string]any{"restarts": plans, "scheduled": scheduled, "errors": errs}
}
