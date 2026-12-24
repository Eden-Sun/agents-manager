package supapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const approvalExpiresMaxSecs = 7 * 24 * 60 * 60

const (
	defaultTTLSecs = 900
	maxTTLSecs     = 3600
)

type approvalIn struct {
	Requester     string  `json:"requester"`
	Purpose       string  `json:"purpose"`
	Scope         string  `json:"scope"`
	TargetCommit  *string `json:"target_commit"`
	ExpiresInSecs *int64  `json:"expires_in_secs"`
	RequestID     *string `json:"request_id"`
	Supersedes    *string `json:"supersedes"`
	Reason        *string `json:"reason"`
}

type decisionIn struct {
	Decision      string  `json:"decision"`
	Actor         *string `json:"actor"`
	Reason        *string `json:"reason"`
	ExpiresInSecs *int64  `json:"expires_in_secs"`
}

type acquireIn struct {
	Owner         string   `json:"owner"`
	ApprovalID    string   `json:"approval_id"`
	Commit        *string  `json:"commit"`
	TTLSecs       *int64   `json:"ttl_secs"`
	RequireIdle   *bool    `json:"require_idle"`
	ExcludeBotIDs []string `json:"exclude_bot_ids" serde:"default"`
	RequestID     *string  `json:"request_id"`
}

type leaseHolderIn struct {
	Owner      string  `json:"owner"`
	Fence      int64   `json:"fence"`
	TTLSecs    *int64  `json:"ttl_secs"`
	LeaseToken *string `json:"lease_token"`
	Force      bool    `json:"force" serde:"default"`
	Reason     *string `json:"reason"`
}

func approvalExpires(secs *int64) (*string, error) {
	if secs == nil {
		return nil, nil
	}
	if *secs < 1 || *secs > approvalExpiresMaxSecs {
		return nil, bad(fmt.Sprintf("expires_in_secs must be 1..=%d", approvalExpiresMaxSecs))
	}
	at := db.IsoIn(*secs)
	return &at, nil
}

func requesterClaim(ctx context.Context, rt *Runtime, r *http.Request, requester string) (bool, error) {
	caller, err := responder.VerifiedBotID(ctx, rt.Store, proofOf(r))
	if err != nil {
		return false, err
	}
	if caller == nil {
		return true, nil
	}
	if requester == *caller {
		return false, nil
	}
	return false, forbiddenBody(map[string]any{
		"error":     "forbidden",
		"reason":    "requester_not_the_caller",
		"message":   "帶了 X-AM-Bot-Id 就只能用自己的名義申請：requester 必須是經驗證的 bot id",
		"requester": requester,
	})
}

func postApproval(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Emit == nil {
		return nil, notWired("approvals")
	}
	var b approvalIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		label string
		value string
		max   int
	}{
		{"requester", b.Requester, maxLabelChars},
		{"scope", b.Scope, maxNoteChars},
		{"reason", deref(b.Reason), maxNoteChars},
		{"supersedes", deref(b.Supersedes), maxLabelChars},
	} {
		if err := bounded(f.label, f.value, f.max); err != nil {
			return nil, err
		}
	}
	if !contains(maintenanceResources, b.Purpose) {
		return nil, bad("purpose must be one of " + rustStrList(maintenanceResources))
	}
	if b.TargetCommit != nil && !validCommit(*b.TargetCommit) {
		return nil, bad("target_commit must be 7-64 hex characters (a git sha)")
	}
	var requestID *string
	if raw, ok := trimmedNonEmpty(b.RequestID); ok {
		v, err := validateRequestID("request_id", raw)
		if err != nil {
			return nil, err
		}
		requestID = &v
	}
	expires, err := approvalExpires(b.ExpiresInSecs)
	if err != nil {
		return nil, err
	}
	unverified, err := requesterClaim(ctx, rt, r, b.Requester)
	if err != nil {
		return nil, err
	}
	var proven *store.ApprovalPrincipal
	if p, ok := principalOf(ctx); ok {
		switch {
		case p.Kind == auth.Bot && !unverified:
			proven = &store.ApprovalPrincipal{Kind: "bot", BotID: p.BotID}
		case p.Kind == auth.User && b.Requester == "principal:user":
			proven = &store.ApprovalPrincipal{Kind: "user"}
		}
	}
	req := store.ApprovalRequest{
		Requester: b.Requester, Purpose: b.Purpose, Scope: b.Scope, TargetCommit: b.TargetCommit, ExpiresAt: expires,
		RequestID: requestID, Supersedes: b.Supersedes, RequestReason: b.Reason, RequesterUnverified: unverified, Principal: proven,
	}
	if proven != nil {
		req.RequesterUnverified = false
	}
	out, err := store.CreateApproval(ctx, rt.Store, req, true)
	if err != nil {
		var mm *store.ApprovalRequestMismatch
		var sr *store.ApprovalSupersedeRefused
		switch {
		case asErr(err, &mm):
			return nil, conflict("approval_request_mismatch", map[string]any{
				"reason": "approval_request_mismatch", "message": mm.Error(), "request_id": mm.RequestID,
				"approval_id": mm.ApprovalID, "field": mm.Field, "existing": mm.Old, "requested": mm.New,
			})
		case asErr(err, &sr):
			return nil, conflict("approval_supersede_refused", map[string]any{
				"reason": sr.Reason, "message": sr.Error(), "supersedes": sr.ApprovalID,
			})
		}
		return nil, up(err)
	}
	a := out.Approval
	if out.Created {
		rt.Emit("supervisor_changed", map[string]any{"approval": a.ToJSON()})
	}
	if out.Superseded != nil {
		rt.Emit("supervisor_changed", map[string]any{"approval_superseded": *out.Superseded, "by": a.ID})
	}
	v := a.ToJSON()
	v["created"] = out.Created
	v["superseded"] = strOrNil(out.Superseded)
	return v, nil
}

func unavailableBody(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnavailable, Body: body}
}

func postApprovalDecision(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Lock == nil || rt.Emit == nil {
		return nil, notWired("approvals")
	}
	id := r.PathValue("id")
	var b decisionIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	if err := bounded("reason", deref(b.Reason), maxNoteChars); err != nil {
		return nil, err
	}
	if err := bounded("actor", deref(b.Actor), maxLabelChars); err != nil {
		return nil, err
	}
	var verified *store.Role
	if b.Decision == "approve" {
		role, err := responder.RequireRole(ctx, rt.Store, proofOf(r))
		if err != nil {
			return nil, err
		}
		verified = &role
	} else {
		role, err := responder.ActorRole(ctx, rt.Store, proofOf(r))
		if err != nil {
			return nil, err
		}
		verified = role
	}
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	var status string
	switch b.Decision {
	case "approve":
		status = "approved"
	case "deny":
		status = "denied"
	case "revoke":
		status = "revoked"
	default:
		return nil, bad("decision must be approve | deny | revoke")
	}
	current, err := store.ApprovalByID(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	if current == nil {
		return nil, notFound("approval")
	}
	if status == "approved" {
		principal, err := store.ApprovalPrincipalOf(ctx, rt.Store, current.ID)
		if err != nil {
			return nil, unavailableBody(map[string]any{"error": "unavailable", "reason": "requester_lookup_failed", "retryable": true, "sent": false,
				"approval_id": current.ID, "message": err.Error()})
		}
		switch {
		case principal == nil:
			return nil, unavailableBody(map[string]any{"error": "unavailable", "reason": "requester_identity_unknown", "retryable": false,
				"sent": false, "approval_id": current.ID, "message": "缺少申請當下的獨立 principal 證據；請重新申請"})
		case principal.Kind == "bot":
			caller, err := responder.VerifiedBotID(ctx, rt.Store, proofOf(r))
			if err != nil {
				return nil, err
			}
			if caller != nil && *caller == principal.BotID {
				return nil, forbiddenBody(map[string]any{"error": "forbidden", "reason": "self_approval_forbidden", "approval_id": current.ID,
					"requester": current.Requester, "message": "不能核准自己送出的申請：換版窗口要由另一個人裁示"})
			}
		}
	}
	if current.Status == status {
		out := current.ToJSON()
		out["idempotent"] = true
		return out, nil
	}
	if status == "approved" && b.ExpiresInSecs == nil && current.ExpiresAt != nil && store.CmpTS(*current.ExpiresAt, db.Now()) <= 0 {
		return nil, conflict("this approval request has already expired; nothing was written", map[string]any{
			"reason":      "approval_expired",
			"approval_id": current.ID,
			"expires_at":  *current.ExpiresAt,
			"hint":        "這筆申請的有效期已過：要核准就帶 expires_in_secs 給新的有效期，否則請申請者重新申請（deny／revoke 不受影響）",
		})
	}
	expires, err := approvalExpires(b.ExpiresInSecs)
	if err != nil {
		return nil, err
	}
	actor := decisionActor(verified, b.Actor)
	allowedFrom := []string{"approved", "pending"}
	if status == "approved" || status == "denied" {
		allowedFrom = []string{"pending"}
	}
	var decided *store.DecidedApproval
	fromStatus := ""
	for _, from := range allowedFrom {
		d, err := store.DecideApprovalFrom(ctx, rt.Store, id, from, status, actor, b.Reason, expires)
		if err != nil {
			return nil, up(err)
		}
		if d != nil {
			decided, fromStatus = d, from
			break
		}
	}
	if decided == nil {
		now, err := store.ApprovalByID(ctx, rt.Store, id)
		if err != nil {
			return nil, up(err)
		}
		var statusNow, decidedBy any
		reason := "already_decided"
		if now != nil {
			statusNow, decidedBy = now.Status, strOrNil(now.DecidedBy)
			if now.Status == "pending" {
				reason = "decided_concurrently"
			}
		}
		return nil, conflict("this approval already has a decision; nothing was written", map[string]any{
			"reason": reason, "approval_id": id, "status": statusNow, "decided_by": decidedBy,
			"allowed_from": allowedFrom, "hint": "翻案要明講 revoke；要重新申請就開一筆新的 approval",
		})
	}
	rt.Emit("supervisor_changed", map[string]any{"approval": decided.Approval.ToJSON()})
	out := decided.Approval.ToJSON()
	out["audit_note_id"] = decided.NoteID
	out["decided_from"] = fromStatus
	return out, nil
}

func postLeaseAcquire(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Maintenance == nil {
		return nil, notWired("leases")
	}
	resource := r.PathValue("resource")
	var b acquireIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	var requestID *string
	if raw, ok := trimmedNonEmpty(b.RequestID); ok {
		v, err := validateRequestID("request_id", raw)
		if err != nil {
			return nil, err
		}
		requestID = &v
	}
	if _, err := requesterClaim(ctx, rt, r, b.Owner); err != nil {
		return nil, err
	}
	ttl := int64(defaultTTLSecs)
	if b.TTLSecs != nil {
		ttl = *b.TTLSecs
	}
	requireIdle := b.RequireIdle == nil || *b.RequireIdle
	return rt.Maintenance.AcquireWithRequest(ctx, AcquireRequest{
		Resource: resource, Owner: b.Owner, ApprovalID: b.ApprovalID, Commit: b.Commit, TTLSecs: ttl,
		RequireIdle: requireIdle, ExcludeBotIDs: nonNilStrings(b.ExcludeBotIDs), RequestID: requestID,
	})
}

func leaseProof(b leaseHolderIn, actor *store.Role) (store.LeaseProof, error) {
	if b.Force {
		if actor == nil {
			return store.LeaseProof{}, forbiddenBody(map[string]any{
				"error": "forbidden", "reason": "lease_force_forbidden",
				"message": "只有 AGM 角色可以強制接管窗口；持有者請用 acquire 當下拿到的 lease_token 交還",
			})
		}
		if _, ok := trimmedNonEmpty(b.Reason); !ok {
			return store.LeaseProof{}, bad("force 需要 --reason（會寫進稽核紀錄）")
		}
		return store.LeaseProof{Kind: store.LeaseProofForced}, nil
	}
	if t, ok := trimmedNonEmpty(b.LeaseToken); ok {
		return store.LeaseProof{Kind: store.LeaseProofToken, Token: t}, nil
	}
	return store.LeaseProof{Kind: store.LeaseProofAbsent}, nil
}

func forceWarn(err error, resource, owner string, actor *store.Role) error {
	if lc, ok := err.(*ports.LcError); ok && lc.Kind == ports.LcForbidden && lc.Body["reason"] == "lease_force_forbidden" {
		role := "none"
		if actor != nil {
			role = actor.AsStr()
		}
		slog.Warn("refused a forced lease release from a caller that is not an AGM role", "resource", resource, "claimed_owner", owner, "role", role)
	}
	return err
}

func leaseForbidden(resource, owner string, hadToken bool) error {
	slog.Warn("refused a lease renew/release without a matching token", "resource", resource, "claimed_owner", owner, "had_token", hadToken)
	reason := "lease_token_required"
	if hadToken {
		reason = "lease_token_mismatch"
	}
	return forbiddenBody(map[string]any{
		"error": "forbidden", "reason": reason,
		"message": "renew／release 要帶 acquire 當下拿到的 lease_token（真的要接管請用 force 並附理由）；租約沒有任何變動",
	})
}

func leaseJSON(l *store.Lease) any {
	if l == nil {
		return nil
	}
	return l.ToJSON(db.Now())
}

func postLeaseRenew(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Maintenance == nil || rt.Lock == nil {
		return nil, notWired("leases")
	}
	resource := r.PathValue("resource")
	var b leaseHolderIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	actor, err := responder.ActorRole(ctx, rt.Store, proofOf(r))
	if err != nil {
		return nil, err
	}
	if b.Force {
		return nil, bad("renew 不接受 force：延長租約要帶 acquire 當下的 lease_token；要接管請 release --force")
	}
	if _, err := requesterClaim(ctx, rt, r, b.Owner); err != nil {
		return nil, err
	}
	unlock, err := rt.Lock.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	ttl := int64(defaultTTLSecs)
	if b.TTLSecs != nil {
		ttl = *b.TTLSecs
	}
	ttl = clamp(ttl, 30, maxTTLSecs)
	held, err := store.LeaseByResource(ctx, rt.Store, resource)
	if err != nil {
		return nil, up(err)
	}
	var approval *store.Approval
	if held != nil && held.ApprovalID != nil {
		if approval, err = store.ApprovalByID(ctx, rt.Store, *held.ApprovalID); err != nil {
			return nil, up(err)
		}
	}
	if approval == nil {
		return nil, conflict("the lease has no valid approval record; release it and request a new window", map[string]any{"reason": "approval_missing"})
	}
	var commit *string
	if held != nil {
		commit = held.TargetCommit
	}
	if reason := approval.Refusal(db.Now(), resource, commit); reason != "" {
		return nil, conflict("the approval behind this lease is no longer valid; release the window and ask again", map[string]any{
			"reason": reason, "approval_id": approval.ID, "status": approval.Status,
		})
	}
	proof, err := leaseProof(b, actor)
	if err != nil {
		return nil, forceWarn(err, resource, b.Owner, actor)
	}
	token, err := store.LeaseToken(ctx, rt.Store, resource)
	if err != nil {
		return nil, up(err)
	}
	if !proof.Allows(token) {
		return nil, leaseForbidden(resource, b.Owner, b.LeaseToken != nil)
	}
	var expiry *string
	if e, ok := approval.EffectiveExpiry(); ok {
		expiry = &e
	}
	deadline := rt.Maintenance.LeaseDeadline(db.IsoIn(ttl), expiry)
	ok, err := store.RenewLease(ctx, rt.Store, resource, b.Owner, b.Fence, deadline)
	if err != nil {
		return nil, up(err)
	}
	if !ok {
		now, err := store.LeaseByResource(ctx, rt.Store, resource)
		if err != nil {
			return nil, up(err)
		}
		return nil, conflict("this lease is no longer yours", map[string]any{"reason": "lease_lost", "lease": leaseJSON(now)})
	}
	l, err := store.LeaseByResource(ctx, rt.Store, resource)
	if err != nil {
		return nil, up(err)
	}
	if l == nil {
		return nil, notFound("lease")
	}
	return l.ToJSON(db.Now()), nil
}

func postLeaseRelease(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Maintenance == nil || rt.Emit == nil {
		return nil, notWired("leases")
	}
	resource := r.PathValue("resource")
	var b leaseHolderIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	actor, err := responder.ActorRole(ctx, rt.Store, proofOf(r))
	if err != nil {
		return nil, err
	}
	if !b.Force {
		if _, err := requesterClaim(ctx, rt, r, b.Owner); err != nil {
			return nil, err
		}
	}
	proof, err := leaseProof(b, actor)
	if err != nil {
		return nil, forceWarn(err, resource, b.Owner, actor)
	}
	released, err := rt.Maintenance.Release(ctx, resource, b.Owner, b.Fence, proof)
	if err != nil {
		if err.Error() == "lease_token_mismatch" {
			return nil, leaseForbidden(resource, b.Owner, b.LeaseToken != nil)
		}
		return nil, up(err)
	}
	if b.Force {
		reason := deref(b.Reason)
		role := "?"
		if actor != nil {
			role = actor.AsStr()
		}
		slog.Warn("a maintenance window was force-released", "resource", resource, "owner", b.Owner, "role", role, "reason", reason)
		_, _ = supervisorinbox.AddNote(ctx, rt.Store, "lease_force_release", map[string]any{
			"resource": resource, "owner": b.Owner, "fence": b.Fence, "reason": reason, "released": released, "by_role": role,
		})
	}
	l, err := store.LeaseByResource(ctx, rt.Store, resource)
	if err != nil {
		return nil, up(err)
	}
	if l == nil {
		return nil, notFound("lease")
	}
	rt.Emit("supervisor_changed", map[string]any{"lease": l.ToJSON(db.Now())})
	return map[string]any{"released": released, "lease": l.ToJSON(db.Now())}, nil
}
