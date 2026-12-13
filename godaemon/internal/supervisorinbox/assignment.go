package supervisorinbox

import (
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const SupervisorID = "AGM"

var ExecutingStates = []string{"queued", "delivered", "unknown"}

var OpenStates = []string{"queued", "delivered", "unknown", "awaiting_review", "blocked", "quota_blocked"}

var StalledStates = []string{"queued", "delivered", "unknown", "awaiting_review"}

func SQLList(states []string) string {
	quoted := make([]string, len(states))
	for i, s := range states {
		quoted[i] = "'" + s + "'"
	}
	return strings.Join(quoted, ",")
}

type Assignment struct {
	ID                   string
	SupervisorID         string
	RequestID            *string
	TargetBotID          string
	ClientRequestID      string
	TurnID               *string
	Text                 string
	Status               string
	Delivery             *string
	Result               *string
	Error                *string
	Attempts             int64
	NextAttemptAt        *string
	CreatedAt            string
	UpdatedAt            string
	CompletedAt          *string
	TurnStatus           *string
	EvidenceComplete     *int64
	ReviewedAt           *string
	ReviewedBy           *string
	ReviewDecision       *string
	ReviewReason         *string
	FollowupAssignmentID *string
	FollowUpOf           *string
	LegacyClosed         int64
	OwnershipJSON        *string
	ExpectsReview        int64
	ResumeAt             *string
	QuotaRetries         int64
	TurnError            *string
	ReviewRole           *string
	ConflictSince        *string
	BusyRounds           int64
}

const AssignmentColumns = "id, supervisor_id, request_id, target_bot_id, client_request_id, turn_id, text, status, delivery, result, error, attempts, next_attempt_at, created_at, updated_at, completed_at, turn_status, evidence_complete, reviewed_at, reviewed_by, review_decision, review_reason, followup_assignment_id, follow_up_of, legacy_closed, ownership_json, expects_review, resume_at, quota_retries, turn_error, review_role, conflict_since, busy_rounds"

type scanner interface {
	Scan(dest ...any) error
}

func ScanAssignment(s scanner) (Assignment, error) {
	var a Assignment
	err := s.Scan(db.StrictDests(
		&a.ID, &a.SupervisorID, &a.RequestID, &a.TargetBotID, &a.ClientRequestID, &a.TurnID, &a.Text, &a.Status,
		&a.Delivery, &a.Result, &a.Error, &a.Attempts, &a.NextAttemptAt, &a.CreatedAt, &a.UpdatedAt, &a.CompletedAt,
		&a.TurnStatus, &a.EvidenceComplete, &a.ReviewedAt, &a.ReviewedBy, &a.ReviewDecision, &a.ReviewReason,
		&a.FollowupAssignmentID, &a.FollowUpOf, &a.LegacyClosed, &a.OwnershipJSON, &a.ExpectsReview, &a.ResumeAt,
		&a.QuotaRetries, &a.TurnError, &a.ReviewRole, &a.ConflictSince, &a.BusyRounds,
	)...)
	return a, err
}

func (a Assignment) IsNotice() bool {
	return a.ExpectsReview == 0
}

func (a Assignment) DispatchCRID() string {
	if a.QuotaRetries <= 0 {
		return a.ClientRequestID
	}
	return a.ClientRequestID + "#r" + strconv.FormatInt(a.QuotaRetries, 10)
}

func (a Assignment) Ownership() []string {
	out := []string{}
	if a.OwnershipJSON == nil {
		return out
	}
	var files []string
	if err := serdejson.UnmarshalString(*a.OwnershipJSON, &files); err != nil {
		return out
	}
	return append(out, files...)
}

func (a Assignment) IsOpen() bool {
	return contains(OpenStates, a.Status)
}

func (a Assignment) IsExecuting() bool {
	return contains(ExecutingStates, a.Status)
}

func (a Assignment) ToJSON() map[string]any {
	kind := "task"
	if a.IsNotice() {
		kind = "notice"
	}
	reviewRole := "responder"
	if a.ReviewRole != nil {
		reviewRole = *a.ReviewRole
	}
	var evidence any
	if a.EvidenceComplete != nil {
		evidence = *a.EvidenceComplete != 0
	}
	return map[string]any{
		"id":                a.ID,
		"target_bot_id":     a.TargetBotID,
		"client_request_id": a.ClientRequestID,
		"turn_id":           optString(a.TurnID),
		"status":            a.Status,
		"text":              a.Text,
		"delivery":          optString(a.Delivery),
		"result":            optString(a.Result),
		"error":             optString(a.Error),
		"attempts":          a.Attempts,
		"busy_rounds":       a.BusyRounds,
		"next_attempt_at":   optString(a.NextAttemptAt),
		"request_id":        optString(a.RequestID),
		"created_at":        a.CreatedAt,
		"updated_at":        a.UpdatedAt,
		"completed_at":      optString(a.CompletedAt),
		"turn_status":       optString(a.TurnStatus),
		"evidence_complete": evidence,
		"open":              a.IsOpen(),
		"awaiting_review":   a.Status == "awaiting_review",
		"review": map[string]any{
			"decision":               optString(a.ReviewDecision),
			"by":                     optString(a.ReviewedBy),
			"at":                     optString(a.ReviewedAt),
			"reason":                 optString(a.ReviewReason),
			"followup_assignment_id": optString(a.FollowupAssignmentID),
		},
		"follow_up_of":   optString(a.FollowUpOf),
		"legacy_closed":  a.LegacyClosed != 0,
		"ownership":      a.Ownership(),
		"review_role":    reviewRole,
		"kind":           kind,
		"expects_review": !a.IsNotice(),
		"resume_at":      optString(a.ResumeAt),
		"quota_retries":  a.QuotaRetries,
		"turn_error":     optString(a.TurnError),
		"conflict_since": optString(a.ConflictSince),
	}
}

func optString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
