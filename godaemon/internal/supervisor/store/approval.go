package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const ApprovalMaxAgeSecs int64 = 24 * 60 * 60

type Approval struct {
	ID                  string  `db:"id"`
	SupervisorID        string  `db:"supervisor_id"`
	Requester           string  `db:"requester"`
	Purpose             string  `db:"purpose"`
	Scope               string  `db:"scope"`
	TargetCommit        *string `db:"target_commit"`
	Status              string  `db:"status"`
	DecidedBy           *string `db:"decided_by"`
	DecidedAt           *string `db:"decided_at"`
	Reason              *string `db:"reason"`
	RequestReason       *string `db:"request_reason"`
	ExpiresAt           *string `db:"expires_at"`
	ClientRequestID     *string `db:"client_request_id"`
	RequesterUnverified int64   `db:"requester_unverified"`
	CreatedAt           string  `db:"created_at"`
	UpdatedAt           string  `db:"updated_at"`
	WaitSince           *string `db:"wait_since"`
}

func (a Approval) EffectiveExpiry() (string, bool) {
	if a.ExpiresAt != nil {
		return *a.ExpiresAt, true
	}
	if a.DecidedAt == nil {
		return "", false
	}
	decided, ok := rstime.ParseRFC3339(*a.DecidedAt)
	if !ok {
		return "", false
	}
	return decided.Instant.Add(time.Duration(ApprovalMaxAgeSecs) * time.Second).UTC().Format(isoLayout), true
}

func (a Approval) WaitingSince() (string, bool) {
	if a.DecidedAt == nil {
		return "", false
	}
	if a.WaitSince != nil && CmpTS(*a.WaitSince, *a.DecidedAt) < 0 {
		return *a.WaitSince, true
	}
	return *a.DecidedAt, true
}

func (a Approval) Refusal(now, resource string, commit *string) string {
	if a.Status != "approved" {
		switch a.Status {
		case "pending":
			return "approval_not_decided"
		case "denied":
			return "approval_denied"
		case "revoked":
			return "approval_revoked"
		case "consumed":
			return "approval_already_used"
		case "superseded":
			return "approval_superseded"
		default:
			return "approval_not_usable"
		}
	}
	if exp, ok := a.EffectiveExpiry(); ok && CmpTS(exp, now) <= 0 {
		return "approval_expired"
	}
	if a.Purpose != resource {
		return "approval_purpose_mismatch"
	}
	switch {
	case a.TargetCommit != nil && commit != nil && *a.TargetCommit != *commit:
		return "approval_commit_mismatch"
	case a.TargetCommit != nil && commit == nil:
		return "approval_commit_required"
	}
	return ""
}

func (a Approval) ToJSON() map[string]any {
	return map[string]any{
		"id":                   a.ID,
		"requester":            a.Requester,
		"purpose":              a.Purpose,
		"scope":                a.Scope,
		"target_commit":        a.TargetCommit,
		"status":               a.Status,
		"decided_by":           a.DecidedBy,
		"decided_at":           a.DecidedAt,
		"reason":               a.Reason,
		"request_reason":       a.RequestReason,
		"expires_at":           a.ExpiresAt,
		"client_request_id":    a.ClientRequestID,
		"requester_unverified": a.RequesterUnverified != 0,
		"wait_since":           a.WaitSince,
		"created_at":           a.CreatedAt,
		"updated_at":           a.UpdatedAt,
	}
}

type ApprovalPrincipal struct {
	Kind  string `json:"kind"`
	BotID string `json:"bot_id,omitempty"`
}

type ApprovalRequest struct {
	Requester           string
	Purpose             string
	Scope               string
	TargetCommit        *string
	ExpiresAt           *string
	RequestID           *string
	Supersedes          *string
	RequestReason       *string
	RequesterUnverified bool
	Principal           *ApprovalPrincipal
}

type ApprovalOutcome struct {
	Approval   Approval
	Created    bool
	Superseded *string
}

type ApprovalRequestMismatch struct {
	RequestID  string
	ApprovalID string
	Field      string
	Old, New   string
}

func (e *ApprovalRequestMismatch) Error() string {
	return fmt.Sprintf("request id `%s` 已經是另一筆申請（%s：`%s` → `%s`），換一個 id 或沿用原本那筆 %s", e.RequestID, e.Field, e.Old, e.New, e.ApprovalID)
}

type ApprovalSupersedeRefused struct {
	ApprovalID string
	Reason     string
}

func (e *ApprovalSupersedeRefused) Error() string {
	return fmt.Sprintf("approval `%s` 不能被這筆取代：%s", e.ApprovalID, e.Reason)
}

type insertFailed struct{ err error }

func (e *insertFailed) Error() string { return e.err.Error() }
func (e *insertFailed) Unwrap() error { return e.err }

func ApprovalByID(ctx context.Context, s *db.CoreStore, id string) (*Approval, error) {
	var out *Approval
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryFirst[Approval](ctx, q, selectApprovalByID, id)
		return err
	})
	return out, err
}

func ApprovalByRequest(ctx context.Context, s *db.CoreStore, requestID string) (*Approval, error) {
	var out *Approval
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryFirst[Approval](ctx, q, selectApprovalByRequest, SupervisorID, requestID)
		return err
	})
	return out, err
}

func ApprovalPrincipalOf(ctx context.Context, s *db.CoreStore, approvalID string) (*ApprovalPrincipal, error) {
	var body *string
	err := s.Read(func(q db.CoreConn) error {
		var err error
		body, err = optionalString(ctx, q, selectApprovalPrincipal, "approval-principal:"+approvalID, SupervisorID)
		return err
	})
	if err != nil || body == nil {
		return nil, err
	}
	return decodeApprovalPrincipal(*body)
}

func decodeApprovalPrincipal(body string) (*ApprovalPrincipal, error) {
	var raw struct {
		Kind  string  `json:"kind"`
		BotID *string `json:"bot_id"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return nil, err
	}
	switch raw.Kind {
	case "user":
		return &ApprovalPrincipal{Kind: "user"}, nil
	case "bot":
		if raw.BotID == nil {
			return nil, errors.New("approval principal bot without bot_id")
		}
		return &ApprovalPrincipal{Kind: "bot", BotID: *raw.BotID}, nil
	}
	return nil, fmt.Errorf("unknown approval principal kind %q", raw.Kind)
}

func sameRequest(existing Approval, requestID string, req ApprovalRequest) (Approval, error) {
	mismatch := func(field, old, new string) error {
		return &ApprovalRequestMismatch{RequestID: requestID, ApprovalID: existing.ID, Field: field, Old: old, New: new}
	}
	if existing.Requester != req.Requester {
		return Approval{}, mismatch("requester", existing.Requester, req.Requester)
	}
	if existing.Purpose != req.Purpose {
		return Approval{}, mismatch("purpose", existing.Purpose, req.Purpose)
	}
	if existing.Scope != req.Scope {
		return Approval{}, mismatch("scope", existing.Scope, req.Scope)
	}
	if deref(existing.TargetCommit) != deref(req.TargetCommit) {
		return Approval{}, mismatch("target_commit", deref(existing.TargetCommit), deref(req.TargetCommit))
	}
	return existing, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func trimmedNonBlank(p *string) *string {
	if p == nil {
		return nil
	}
	t := strings.TrimSpace(*p)
	if t == "" {
		return nil
	}
	return &t
}

func CreateApproval(ctx context.Context, s *db.CoreStore, req ApprovalRequest, notify bool) (ApprovalOutcome, error) {
	rid := trimmedNonBlank(req.RequestID)
	reason := trimmedNonBlank(req.RequestReason)
	if rid != nil {
		existing, err := ApprovalByRequest(ctx, s, *rid)
		if err != nil {
			return ApprovalOutcome{}, err
		}
		if existing != nil {
			a, err := sameRequest(*existing, *rid, req)
			return ApprovalOutcome{Approval: a}, err
		}
	}
	id := db.NewULID()
	now := db.Now()
	var superseded *string
	err := s.Write(ctx, func(q db.CoreConn) error {
		superseded = nil
		var waitSince *string
		target := trimmedNonBlank(req.Supersedes)
		auto := false
		if target == nil {
			cand, err := optionalString(ctx, q, selectSupersedeTarget, SupervisorID, req.Requester, req.Purpose)
			if err != nil {
				return err
			}
			if cand != nil {
				target = cand
				auto = true
			}
		}
		if target != nil {
			old, err := queryFirst[Approval](ctx, q, selectApprovalByID, *target)
			if err != nil {
				return err
			}
			bail := func(reason string) (*Approval, error) {
				if auto {
					return nil, nil
				}
				return nil, &ApprovalSupersedeRefused{ApprovalID: *target, Reason: reason}
			}
			var o *Approval
			switch {
			case old != nil && old.Requester != req.Requester:
				o, err = bail("not_the_same_requester")
			case old != nil && old.Purpose != req.Purpose:
				o, err = bail("purpose_mismatch")
			case old != nil:
				o = old
			default:
				o, err = bail("approval_not_found")
			}
			if err != nil {
				return err
			}
			if o != nil {
				expired := o.ExpiresAt != nil && CmpTS(*o.ExpiresAt, now) <= 0
				live := (o.Status == "pending" || o.Status == "approved") && !expired
				stalePending := auto && o.Status == "pending" && expired
				if live || stalePending {
					if _, err := exec(ctx, q, supersedeApproval, now, o.ID, o.Status); err != nil {
						return err
					}
					switch {
					case !live:
						waitSince = nil
					case o.Status == "approved":
						if w, ok := o.WaitingSince(); ok {
							waitSince = &w
						}
					default:
						waitSince = o.WaitSince
					}
					body, err := serdejson.MarshalSortedString(map[string]any{
						"approval_id": o.ID, "from": o.Status, "to": "superseded", "actor": req.Requester,
						"reason": "superseded by " + id,
					})
					if err != nil {
						return err
					}
					if _, err := exec(ctx, q, insertApprovalNote, db.NewULID(), SupervisorID, "approval_decision", body, now); err != nil {
						return err
					}
					if _, err := exec(ctx, q, handleApprovalInbox, now, SupervisorID, "approval:"+o.ID+":requested"); err != nil {
						return err
					}
					oid := o.ID
					superseded = &oid
				}
			}
		}
		if _, err := exec(ctx, q, insertApprovalRow, id, SupervisorID, req.Requester, boolInt(req.RequesterUnverified), req.Purpose, req.Scope,
			req.TargetCommit, req.ExpiresAt, rid, reason, waitSince, now, now); err != nil {
			return &insertFailed{err: err}
		}
		if req.Principal != nil {
			body, err := serdejson.MarshalString(req.Principal)
			if err != nil {
				return err
			}
			if _, err := exec(ctx, q, insertApprovalPrincipal, "approval-principal:"+id, SupervisorID, body, now); err != nil {
				return err
			}
		}
		if notify {
			row, err := queryFirst[Approval](ctx, q, selectApprovalByID, id)
			if err != nil {
				return err
			}
			if _, _, err := supervisorinbox.PushInboxTx(ctx, q, "approval:"+id+":requested", "approval_requested", nil, nil, nil, row.ToJSON()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		var ins *insertFailed
		if !errors.As(err, &ins) {
			return ApprovalOutcome{}, err
		}
		if rid == nil {
			return ApprovalOutcome{}, ins.err
		}
		existing, lerr := ApprovalByRequest(ctx, s, *rid)
		if lerr != nil {
			return ApprovalOutcome{}, lerr
		}
		if existing == nil {
			return ApprovalOutcome{}, ins.err
		}
		a, serr := sameRequest(*existing, *rid, req)
		return ApprovalOutcome{Approval: a}, serr
	}
	created, err := ApprovalByID(ctx, s, id)
	if err != nil {
		return ApprovalOutcome{}, err
	}
	if created == nil {
		return ApprovalOutcome{}, fmt.Errorf("approval %s missing right after insert", id)
	}
	return ApprovalOutcome{Approval: *created, Created: true, Superseded: superseded}, nil
}

type DecidedApproval struct {
	Approval Approval
	NoteID   string
}

func DecideApprovalFrom(ctx context.Context, s *db.CoreStore, id, fromStatus, status, actor string, reason, expiresAt *string) (*DecidedApproval, error) {
	now := db.Now()
	noteID := db.NewULID()
	var out *DecidedApproval
	err := s.Write(ctx, func(q db.CoreConn) error {
		out = nil
		keeps := status == "consumed" || status == "superseded"
		n, err := exec(ctx, q, decideApprovalFromSQL, status, boolInt(keeps), actor, boolInt(keeps), now, reason, expiresAt, now, id, fromStatus)
		if err != nil || n == 0 {
			return err
		}
		body, err := serdejson.MarshalSortedString(map[string]any{
			"approval_id": id, "from": fromStatus, "to": status, "actor": actor, "reason": reason,
		})
		if err != nil {
			return err
		}
		if _, err := exec(ctx, q, insertApprovalNote, noteID, SupervisorID, "approval_decision", body, now); err != nil {
			return err
		}
		if fromStatus == "pending" {
			if _, err := exec(ctx, q, handleApprovalInbox, now, SupervisorID, "approval:"+id+":requested"); err != nil {
				return err
			}
		}
		row, err := queryFirst[Approval](ctx, q, selectApprovalByID, id)
		if err != nil {
			return err
		}
		if row == nil {
			return fmt.Errorf("approval %s vanished during decision", id)
		}
		out = &DecidedApproval{Approval: *row, NoteID: noteID}
		return nil
	})
	return out, err
}

func OldestLiveWindowApproval(ctx context.Context, s *db.CoreStore, now string) (*Approval, error) {
	stmt := strings.NewReplacer(
		"{expires_at}", tsSQL("expires_at"),
		"{decided}", tsSQL("decided_at"),
	).Replace(oldestLiveWindowSQL)
	var out *Approval
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryFirst[Approval](ctx, q, stmt, now, db.IsoIn(-ApprovalMaxAgeSecs), SupervisorID)
		return err
	})
	return out, err
}
