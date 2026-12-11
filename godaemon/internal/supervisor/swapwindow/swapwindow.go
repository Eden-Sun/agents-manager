package swapwindow

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	ApprovalTTLSecs int64 = 6 * 3600
	DeployStaleSecs int64 = 15 * 60
)

var lookupDone = func() {}

func ApprovalFor(ctx context.Context, s *db.CoreStore, owner, commit, actor, runningSHA string) (string, error) {
	return approvalForAt(ctx, s, owner, commit, actor, runningSHA, db.Now())
}

func approvalForAt(ctx context.Context, s *db.CoreStore, owner, commit, actor, runningSHA, now string) (string, error) {
	var live *store.Approval
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		live, err = store.FirstApproval(ctx, q, `SELECT * FROM supervisor_approvals
          WHERE supervisor_id=? AND requester=? AND purpose='restart' AND status='approved' AND decided_by=?
            AND (expires_at IS NULL OR `+store.TsSQL("expires_at")+` > ?)
          ORDER BY rowid DESC LIMIT 1`, store.SupervisorID, owner, actor, now)
		return err
	}); err != nil {
		return "", err
	}
	if live != nil && live.TargetCommit != nil && *live.TargetCommit == commit {
		return live.ID, nil
	}
	var carried *string
	if live == nil {
		w, err := givenBackWait(ctx, s, owner, actor, now, runningSHA)
		if err != nil {
			return "", err
		}
		carried = w
	}
	lookupDone()
	expires := db.IsoIn(ApprovalTTLSecs)
	scope := "例行自動部署換版 " + commit + "（daemon-swap 自動核准）"
	rid := "auto-deploy-restart-" + db.NewULID()
	var supersedes *string
	if live != nil {
		supersedes = &live.ID
	}
	created, err := store.CreateApproval(ctx, s, store.ApprovalRequest{
		Requester: owner, Purpose: "restart", Scope: scope, TargetCommit: &commit, ExpiresAt: &expires,
		RequestID: &rid, Supersedes: supersedes, RequesterUnverified: true,
	}, false)
	if err != nil {
		return "", err
	}
	id := created.Approval.ID
	if carried != nil {
		if err := s.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, "UPDATE supervisor_approvals SET wait_since=? WHERE id=? AND status='pending'", *carried, id)
			return err
		}); err != nil {
			return "", err
		}
	}
	reason := "例行自動部署：建置與整樹測試在推 main 前後已由 ubuntu-ci 驗過"
	if _, err := store.DecideApprovalFrom(ctx, s, id, "pending", "approved", actor, &reason, nil); err != nil {
		return "", err
	}
	return id, nil
}

func givenBackWait(ctx context.Context, s *db.CoreStore, owner, actor, now, runningSHA string) (*string, error) {
	var last *store.Approval
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		last, err = store.FirstApproval(ctx, q, `SELECT * FROM supervisor_approvals
          WHERE supervisor_id=? AND requester=? AND purpose='restart' AND decided_by=?
          ORDER BY rowid DESC LIMIT 1`, store.SupervisorID, owner, actor)
		return err
	}); err != nil || last == nil {
		return nil, err
	}
	givenBack := last.Status == "consumed" && last.Reason != nil && *last.Reason == maint.ReleasedReason
	recent := maint.WaitedSecs(last.UpdatedAt, now) < DeployStaleSecs
	swapped := last.TargetCommit != nil && strings.HasPrefix(runningSHA, *last.TargetCommit)
	if !givenBack || !recent || swapped {
		return nil, nil
	}
	w, ok := last.WaitingSince()
	if !ok {
		return nil, nil
	}
	return &w, nil
}

func KeepAfter(err error) bool {
	e, ok := err.(*maint.Error)
	if !ok {
		return false
	}
	switch e.Kind {
	case "conflict":
		if r, _ := e.Detail["reason"].(string); r == "not_idle" {
			return true
		}
		inner, _ := e.Detail["detail"].(map[string]any)
		r, _ := inner["reason"].(string)
		return r == "not_idle"
	case "upstream", "unavailable":
		return true
	}
	return false
}

func HeldByApproval(err error, approvalID string) bool {
	e, ok := err.(*maint.Error)
	if !ok || e.Kind != "conflict" {
		return false
	}
	if r, _ := e.Detail["reason"].(string); r != "lease_held" {
		return false
	}
	lease, _ := e.Detail["lease"].(map[string]any)
	held, _ := lease["held"].(bool)
	var id string
	read := false
	switch v := lease["approval_id"].(type) {
	case string:
		id, read = v, true
	case *string:
		if v != nil {
			id, read = *v, true
		}
	}
	return held && read && id == approvalID
}
