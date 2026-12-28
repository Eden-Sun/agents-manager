package maint

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

var supervisorLock sync.Mutex

type AcquireRequest struct {
	Resource    string
	Owner       string
	ApprovalID  string
	Commit      *string
	TTLSecs     int64
	RequireIdle bool
	Exclude     []string
	RequestID   *string
}

func (d Deps) Acquire(ctx context.Context, req AcquireRequest) (map[string]any, error) {
	var rid *string
	if req.RequestID != nil {
		t := strings.TrimSpace(*req.RequestID)
		switch {
		case t == "":
			return nil, &Error{Kind: "bad", Msg: "request_id must not be empty"}
		case len(t) > 200:
			return nil, &Error{Kind: "bad", Msg: "request_id is too long (max 200)"}
		}
		rid = &t
	}
	if !slices.Contains(Resources, req.Resource) {
		return nil, &Error{Kind: "bad", Msg: "unknown lease resource: " + req.Resource}
	}
	if req.Commit != nil && !ValidCommit(*req.Commit) {
		return nil, &Error{Kind: "bad", Msg: "commit must be 7-64 hex characters (a git sha)"}
	}
	if slices.Contains(Exclusive, req.Resource) && !req.RequireIdle {
		return nil, &Error{Kind: "bad", Msg: fmt.Sprintf("the `%s` window cannot skip the idle check; wait for a safe window instead", req.Resource)}
	}
	result, err := d.acquireLocked(ctx, req, rid, nil)
	if err != errProbeNeeded {
		return result, err
	}
	n := d.codeCommits(ctx)
	if err := ctx.Err(); err != nil {
		return nil, &Error{Kind: "upstream", Msg: err.Error()}
	}
	return d.acquireLocked(ctx, req, rid, &n)
}

var errProbeNeeded = errors.New("maintenance needs deploy status")

func (d Deps) acquireLocked(ctx context.Context, req AcquireRequest, rid *string, commits *uint64) (map[string]any, error) {
	ttl := min(max(req.TTLSecs, 30), MaxTTLSecs)
	supervisorLock.Lock()
	defer supervisorLock.Unlock()

	approval, err := store.ApprovalByID(ctx, d.Store, req.ApprovalID)
	if err != nil {
		return nil, &Error{Kind: "upstream", Msg: err.Error()}
	}
	if approval == nil {
		return nil, &Error{Kind: "not_found", Msg: "approval not found"}
	}
	if reason := approval.Refusal(db.Now(), req.Resource, req.Commit); reason != "" {
		return nil, conflict("the approval does not cover this operation", map[string]any{
			"reason": reason, "approval_id": approval.ID, "status": approval.Status,
			"target_commit": approval.TargetCommit, "requested_commit": req.Commit,
		})
	}
	if approval.Requester != req.Owner {
		return nil, conflict("the approval was granted to someone else", map[string]any{
			"reason": "approval_owner_mismatch", "approval_id": approval.ID, "requester": approval.Requester, "owner": req.Owner,
			"hint": "acquire 的 --owner 要跟申請時的 --requester 一樣；要自己開窗口就自己申請一筆",
		})
	}
	now := db.Now()
	l, err := store.LeaseByResource(ctx, d.Store, req.Resource)
	if err != nil {
		return nil, &Error{Kind: "upstream", Msg: err.Error()}
	}
	if l != nil {
		used := l.ReleasedAt != nil || !l.HeldAt(now)
		if used && l.ApprovalID != nil && *l.ApprovalID == approval.ID {
			_, _ = store.DecideApprovalFrom(ctx, d.Store, approval.ID, "approved", "consumed", "daemon", strPtr("lease expired"), nil)
			return nil, conflict("this approval already opened a window that expired without being released", map[string]any{
				"reason": "approval_already_used", "approval_id": approval.ID, "fence": l.Fence,
				"hint": "那個窗口已經用掉這筆核准；要再開一個窗口請重新申請",
			})
		}
	}
	if rid != nil && l != nil {
		detail := parseDetail(l.DetailJSON)
		same := l.HeldAt(now) && l.Owner != nil && *l.Owner == req.Owner &&
			l.ApprovalID != nil && *l.ApprovalID == approval.ID &&
			sameCommit(l.TargetCommit, req.Commit) &&
			detail["request_hash"] == RequestHash(*rid)
		if same {
			slog.Info("maintenance lease acquire replayed by request_id", "resource", req.Resource, "owner", req.Owner, "fence", l.Fence)
			return map[string]any{"lease": l.ToJSON(now), "lease_token": l.LeaseToken, "approval": approval.ToJSON(), "safety": detail["safety"], "replayed": true}, nil
		}
	}

	principal, err := store.ApprovalPrincipalOf(ctx, d.Store, approval.ID)
	if err != nil {
		return nil, &Error{Kind: "upstream", Msg: err.Error()}
	}
	var selfBot *string
	if principal != nil && principal.Kind == "bot" {
		b := principal.BotID
		selfBot = &b
	}
	if slices.Contains(Exclusive, req.Resource) {
		for _, id := range req.Exclude {
			if selfBot == nil || id != *selfBot {
				return nil, conflict("a restart window may only ignore the requester's own bot", map[string]any{
					"reason": "exclude_not_requester", "excluded": id, "requester": approval.Requester, "requester_bot_id": selfBot,
					"hint": "--exclude-bot 只能指到申請這筆核准的那顆 bot；別顆 bot 正在跑就等它，不要把它排掉",
				})
			}
		}
	}
	if commits == nil && (d.Probes != nil || d.CodeCommits != nil) {
		if esc := d.escalationWithoutProbe(approval, now); esc != nil && !esc.Escalated {
			return nil, errProbeNeeded
		}
	}
	d.CodeCommits = func(context.Context) uint64 {
		if commits == nil {
			return 0
		}
		return *commits
	}
	owner := req.Owner
	safety, err := d.Safety(ctx, req.Exclude, &approval.ID, &owner)
	if err != nil {
		return nil, &Error{Kind: "upstream", Msg: err.Error()}
	}
	if req.RequireIdle && safety["safe"] != true {
		waited, hasWaited := safety["waited_secs"].(int64)
		threshold, _ := safety["escalate_after_secs"].(int64)
		var eta *string
		var hint any
		if escalated, _ := safety["escalated"].(bool); hasWaited && !escalated && waited < threshold {
			at := db.IsoIn(threshold - waited)
			eta = &at
			hint = fmt.Sprintf("同一張核准等滿 %ds 之後 working 就不再擋（只剩送達臨界區、通話中、別人的租約、讀不到狀態）；預計 %s 可以拿。帶同一張 --approval 再試，換一張會重算。", threshold, at)
		}
		return nil, conflict("something is still running; wait for a safe window", map[string]any{
			"reason": "not_idle", "waited_secs": waited, "escalate_after_secs": threshold, "escalates_at": eta, "hint": hint, "safety": safety,
		})
	}

	expiresAt := LeaseDeadline(db.IsoIn(ttl), approvalExpiry(approval))
	quiet := slices.Contains(Exclusive, req.Resource)
	var excludeSelf *string
	if quiet {
		excludeSelf = ExcludeFromQuiet(req.Exclude, selfBot)
	}
	var requestHash *string
	if rid != nil {
		h := RequestHash(*rid)
		requestHash = &h
	}
	detail := map[string]any{"require_idle": req.RequireIdle, "safety": safety, "excluded_self": excludeSelf, "request_hash": requestHash}
	if quiet && safety["call_interrupt_allowed"] != true && d.ActiveCalls != nil {
		if live := d.ActiveCalls(); len(live) > 0 && len(safety["calls"].([]map[string]any)) == 0 {
			return nil, conflict("a voice call started while this window was being taken", map[string]any{
				"reason": "not_idle", "raced": true, "checked_at": db.Now(), "call_bot_id": live[0], "call_bot_ids": live,
				"hint": "safety 讀完到拿租約之間開始了語音通話；等掛斷後再試",
			})
		}
	}
	var lease *store.Lease
	take := func() (err error) {
		lease, err = store.AcquireLease(ctx, d.Store, store.AcquireLeaseRequest{
			Resource: req.Resource, Owner: req.Owner, ApprovalID: &approval.ID, TargetCommit: req.Commit,
			ExpiresAt: expiresAt, QuietDelivery: quiet, ExcludeBot: excludeSelf, Detail: detail,
		})
		return err
	}
	untyped := true
	if quiet && d.Typing != nil {
		untyped, err = d.Typing.WhileQuiet(excludeSelf, take)
	} else {
		err = take()
	}
	if err != nil {
		return nil, &Error{Kind: "upstream", Msg: err.Error()}
	}
	if !untyped {
		return nil, racedDelivery()
	}
	if lease == nil {
		held, err := store.LeaseByResource(ctx, d.Store, req.Resource)
		if err != nil {
			return nil, &Error{Kind: "upstream", Msg: err.Error()}
		}
		if held == nil || !held.HeldAt(db.Now()) {
			racing, err := store.DeliveryCriticalAnywhere(ctx, d.Store)
			if err != nil {
				racing = true
			}
			if racing {
				return nil, racedDelivery()
			}
		}
		var heldJSON any
		if held != nil {
			heldJSON = held.ToJSON(db.Now())
		}
		return nil, conflict("someone else holds this window", map[string]any{"reason": "lease_held", "lease": heldJSON})
	}
	escalated, _ := safety["escalated"].(bool)
	waited, _ := safety["waited_secs"].(int64)
	slog.Info("maintenance lease acquired", "resource", req.Resource, "owner", req.Owner, "fence", lease.Fence, "escalated", escalated, "waited", waited)
	if d.Emit != nil {
		d.Emit("supervisor_changed", map[string]any{"lease": lease.ToJSON(db.Now())})
	}
	return map[string]any{"lease": lease.ToJSON(db.Now()), "lease_token": lease.LeaseToken, "approval": approval.ToJSON(), "safety": safety}, nil
}

func racedDelivery() error {
	return conflict("a prompt entered the delivery critical section while this window was being taken", map[string]any{
		"reason": "not_idle", "raced": true, "checked_at": db.Now(),
		"hint": "safety 讀完到拿租約之間有一則 prompt 進來了；再問一次 safety 然後重試",
	})
}

func approvalExpiry(a *store.Approval) *string {
	exp, ok := a.EffectiveExpiry()
	if !ok {
		return nil
	}
	return &exp
}

func sameCommit(stored, requested *string) bool {
	return deref(stored) == deref(requested)
}

func parseDetail(raw string) map[string]any {
	var m map[string]any
	if err := jsonUnmarshal(raw, &m); err != nil {
		return map[string]any{}
	}
	return m
}

func strPtr(s string) *string { return &s }
