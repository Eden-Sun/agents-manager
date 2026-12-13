package c6

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const supervisorID = "AGM"

var openStates = []string{"queued", "delivered", "unknown", "awaiting_review", "blocked", "quota_blocked"}

var assignmentStates = []string{"queued", "delivered", "unknown", "awaiting_review", "blocked", "quota_blocked", "completed", "failed", "cancelled", "superseded"}

const evidenceContentLimit = 16000

func init() {
	deps.Route("/api/supervisor/approvals", deps.UserAndProxiedBot, http.HandlerFunc(approvals))
	deps.Route("/api/supervisor/leases", deps.UserAndProxiedBot|deps.LiveService, http.HandlerFunc(leases))
	deps.Route("/api/supervisor/incidents", deps.UserAndProxiedBot, http.HandlerFunc(incidents))
	deps.Route("/api/supervisor/evidence", deps.UserAndProxiedBot, http.HandlerFunc(evidence))
	deps.Route("/api/supervisor/assignments", deps.UserAndProxiedBot, http.HandlerFunc(assignmentList))
	deps.Route("/api/supervisor/assignments/{id}", deps.UserAndProxiedBot, http.HandlerFunc(assignmentDetail))
}

type approval struct {
	ID                  string  `json:"id"`
	Requester           string  `json:"requester"`
	Purpose             string  `json:"purpose"`
	Scope               string  `json:"scope"`
	TargetCommit        *string `json:"target_commit"`
	Status              string  `json:"status"`
	DecidedBy           *string `json:"decided_by"`
	DecidedAt           *string `json:"decided_at"`
	Reason              *string `json:"reason"`
	RequestReason       *string `json:"request_reason"`
	ExpiresAt           *string `json:"expires_at"`
	ClientRequestID     *string `json:"client_request_id"`
	RequesterUnverified bool    `json:"requester_unverified"`
	WaitSince           *string `json:"wait_since"`
	CreatedAt           string  `json:"created_at"`
	UpdatedAt           string  `json:"updated_at"`
}

func approvals(w http.ResponseWriter, r *http.Request) {
	var idPtr *string
	if !axumbody.Query(w, r, axumjson.Option("id", &idPtr)) {
		return
	}
	d, ok := bound(w)
	if !ok {
		return
	}
	ctx := r.Context()
	id := ""
	if idPtr != nil {
		id = strings.TrimSpace(*idPtr)
	}
	var rows []approval
	var err error
	if id != "" {
		rows, err = approvalRows(ctx, d, approvalCols+` WHERE id = ?`, []any{id})
	} else {
		rows, err = approvalRows(ctx, d, approvalCols+` WHERE supervisor_id = ? ORDER BY created_at DESC LIMIT ?`, []any{supervisorID, 100})
	}
	if err != nil {
		writeUpstream(w, err)
		return
	}
	ids := make([]string, 0, len(rows))
	for _, a := range rows {
		ids = append(ids, a.ID)
	}
	history, err := decisionsFor(ctx, d, ids)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		v := approvalJSON(a)
		dec := history[a.ID]
		if dec == nil {
			dec = []map[string]any{}
		}
		v["decisions"] = dec
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": out})
}

const approvalCols = `SELECT id, requester, purpose, scope, target_commit, status, decided_by, decided_at, reason, request_reason, expires_at, client_request_id, requester_unverified, wait_since, created_at, updated_at FROM supervisor_approvals`

func approvalRows(ctx context.Context, d *sql.DB, query string, args []any) ([]approval, error) {
	return listRows(ctx, d, query, args, func(rows *sql.Rows) (approval, error) {
		var a approval
		var unverified int64
		err := rows.Scan(db.StrictDests(&a.ID, &a.Requester, &a.Purpose, &a.Scope, &a.TargetCommit, &a.Status, &a.DecidedBy, &a.DecidedAt, &a.Reason, &a.RequestReason, &a.ExpiresAt, &a.ClientRequestID, &unverified, &a.WaitSince, &a.CreatedAt, &a.UpdatedAt)...)
		a.RequesterUnverified = unverified != 0
		return a, err
	})
}

func approvalJSON(a approval) map[string]any {
	return map[string]any{
		"id": a.ID, "requester": a.Requester, "purpose": a.Purpose, "scope": a.Scope,
		"target_commit": a.TargetCommit, "status": a.Status, "decided_by": a.DecidedBy,
		"decided_at": a.DecidedAt, "reason": a.Reason, "request_reason": a.RequestReason,
		"expires_at": a.ExpiresAt, "client_request_id": a.ClientRequestID,
		"requester_unverified": a.RequesterUnverified, "wait_since": a.WaitSince,
		"created_at": a.CreatedAt, "updated_at": a.UpdatedAt,
	}
}

func decisionsFor(ctx context.Context, d *sql.DB, ids []string) (map[string][]map[string]any, error) {
	out := map[string][]map[string]any{}
	if len(ids) == 0 {
		return out, nil
	}
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := d.QueryContext(ctx, `SELECT body, created_at FROM supervisor_notes WHERE supervisor_id = ? AND kind = 'approval_decision'
           AND CASE WHEN json_valid(body) THEN json_extract(body, '$.approval_id') END IN (SELECT value FROM json_each(?))
         ORDER BY created_at ASC, rowid ASC`, supervisorID, string(idsJSON))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var body, at string
		if err := rows.Scan(db.StrictDests(&body, &at)...); err != nil {
			return nil, err
		}
		var v map[string]any
		if err := serdejson.UnmarshalString(body, &v); err != nil || v == nil {
			continue
		}
		id, ok := v["approval_id"].(string)
		if !ok {
			continue
		}
		v["at"] = at
		out[id] = append(out[id], v)
	}
	return out, rows.Err()
}

type lease struct {
	Resource     string
	Owner        *string
	ApprovalID   *string
	Fence        int64
	TargetCommit *string
	AcquiredAt   *string
	ExpiresAt    *string
	ReleasedAt   *string
}

func leases(w http.ResponseWriter, r *http.Request) {
	d, ok := bound(w)
	if !ok {
		return
	}
	rows, err := listRows(r.Context(), d,
		`SELECT resource, owner, approval_id, fence, target_commit, acquired_at, expires_at, released_at FROM supervisor_leases ORDER BY resource`, nil,
		func(rows *sql.Rows) (lease, error) {
			var l lease
			err := rows.Scan(db.StrictDests(&l.Resource, &l.Owner, &l.ApprovalID, &l.Fence, &l.TargetCommit, &l.AcquiredAt, &l.ExpiresAt, &l.ReleasedAt)...)
			return l, err
		})
	if err != nil {
		writeUpstream(w, err)
		return
	}
	now := nowRFC3339()
	out := make([]map[string]any, 0, len(rows))
	for _, l := range rows {
		out = append(out, map[string]any{
			"resource": l.Resource, "owner": l.Owner, "approval_id": l.ApprovalID, "fence": l.Fence,
			"target_commit": l.TargetCommit, "acquired_at": l.AcquiredAt, "expires_at": l.ExpiresAt,
			"released_at": l.ReleasedAt, "held": heldAt(l, now),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"leases": out})
}

func heldAt(l lease, now string) bool {
	return l.ReleasedAt == nil && l.ExpiresAt != nil && cmpTS(*l.ExpiresAt, now) > 0
}

func cmpTS(a, b string) int {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	if errA == nil && errB == nil {
		switch {
		case ta.Before(tb):
			return -1
		case ta.After(tb):
			return 1
		}
		return 0
	}
	return strings.Compare(a, b)
}

func nowRFC3339() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

type incident struct {
	ID          string
	Kind        string
	Resource    string
	Severity    string
	Status      string
	DetailJSON  string
	Occurrences int64
	FirstSeenAt string
	LastSeenAt  string
	ResolvedAt  *string
}

func incidents(w http.ResponseWriter, r *http.Request) {
	var allPtr *string
	var limitPtr *int64
	if !axumbody.Query(w, r, axumjson.Option("all", &allPtr), axumjson.OptionI64("limit", &limitPtr)) {
		return
	}
	d, ok := bound(w)
	if !ok {
		return
	}
	all := allPtr != nil && isTruthy(*allPtr)
	limit := int64(100)
	if limitPtr != nil {
		limit = min(max(*limitPtr, 1), 1000)
	}
	var err error
	scan := func(rows *sql.Rows) (incident, error) {
		var in incident
		err := rows.Scan(db.StrictDests(&in.ID, &in.Kind, &in.Resource, &in.Severity, &in.Status, &in.DetailJSON, &in.Occurrences, &in.FirstSeenAt, &in.LastSeenAt, &in.ResolvedAt)...)
		return in, err
	}
	const cols = `SELECT id, kind, resource, severity, status, detail_json, occurrences, first_seen_at, last_seen_at, resolved_at FROM supervisor_incidents `
	var rows []incident
	if all {
		rows, err = listRows(r.Context(), d, cols+`WHERE supervisor_id = ? ORDER BY first_seen_at DESC LIMIT ?`, []any{supervisorID, limit}, scan)
	} else {
		rows, err = listRows(r.Context(), d, cols+`WHERE supervisor_id = ? AND status = 'open' ORDER BY first_seen_at ASC`, []any{supervisorID}, scan)
	}
	if err != nil {
		writeUpstream(w, err)
		return
	}
	open, err := countOpenIncidents(r.Context(), d)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, in := range rows {
		out = append(out, incidentJSON(in))
	}
	writeJSON(w, http.StatusOK, map[string]any{"incidents": out, "open": open, "all": all})
}

func countOpenIncidents(ctx context.Context, d *sql.DB) (int, error) {
	rows, err := listRows(ctx, d, `SELECT id FROM supervisor_incidents WHERE supervisor_id = ? AND status = 'open'`, []any{supervisorID},
		func(rows *sql.Rows) (string, error) {
			var id string
			err := rows.Scan(db.StrictDests(&id)...)
			return id, err
		})
	return len(rows), err
}

func incidentJSON(in incident) map[string]any {
	var detail any = map[string]any{}
	var v any
	if err := serdejson.UnmarshalString(in.DetailJSON, &v); err == nil {
		detail = v
	}
	return map[string]any{
		"id": in.ID, "kind": in.Kind, "resource": in.Resource, "severity": in.Severity,
		"status": in.Status, "detail": detail, "occurrences": in.Occurrences,
		"first_seen_at": in.FirstSeenAt, "last_seen_at": in.LastSeenAt, "resolved_at": in.ResolvedAt,
	}
}

func isTruthy(s string) bool {
	return s == "1" || s == "true" || s == "yes"
}

type evidenceRow struct {
	ID              string  `json:"id"`
	BotID           string  `json:"bot_id"`
	BotName         string  `json:"bot_name"`
	ProjectID       string  `json:"project_id"`
	ProjectLabel    string  `json:"project_label"`
	BotDeleted      bool    `json:"bot_deleted"`
	TurnID          *string `json:"turn_id"`
	Role            string  `json:"role"`
	RelayFrom       *string `json:"relay_from"`
	RelayUnverified bool    `json:"relay_unverified"`
	Content         string  `json:"content"`
	Source          string  `json:"source"`
	Incomplete      bool    `json:"incomplete"`
	RewoundAt       *string `json:"rewound_at"`
	CreatedAt       string  `json:"created_at"`
}

func evidence(w http.ResponseWriter, r *http.Request) {
	var q string
	var botIDPtr, projectIDPtr, beforePtr *string
	var limitPtr *int64
	if !axumbody.Query(w, r,
		axumjson.Need("q", &q),
		axumjson.Option("bot_id", &botIDPtr),
		axumjson.Option("project_id", &projectIDPtr),
		axumjson.Option("before", &beforePtr),
		axumjson.OptionI64("limit", &limitPtr),
	) {
		return
	}
	d, ok := bound(w)
	if !ok {
		return
	}
	needle := strings.TrimSpace(q)
	if needle == "" || utf8.RuneCountInString(needle) > 500 {
		writeBad(w, "q must contain 1–500 characters")
		return
	}
	var cursor []string
	if beforePtr != nil {
		c, err := parseCursor(*beforePtr)
		if err != nil {
			writeBad(w, "invalid evidence cursor")
			return
		}
		cursor = c
	}
	limit := int64(20)
	if limitPtr != nil {
		limit = min(max(*limitPtr, 1), 100)
	}
	pattern := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(needle) + "%"
	var botID, projectID, cursorAt, cursorID any
	if botIDPtr != nil {
		botID = *botIDPtr
	}
	if projectIDPtr != nil {
		projectID = *projectIDPtr
	}
	if cursor != nil {
		cursorAt, cursorID = cursor[0], cursor[1]
	}
	rows, err := listRows(r.Context(), d,
		`SELECT m.id, b.id, b.name, p.id, p.label, b.deleted_at IS NOT NULL, m.turn_id, m.role,
                  m.relay_from, m.relay_unverified != 0, m.content, m.source, m.incomplete != 0, m.rewound_at, m.created_at
           FROM messages m JOIN conversations c ON c.id = m.conversation_id
           JOIN bots b ON b.id = c.bot_id JOIN projects p ON p.id = b.project_id
           WHERE m.content LIKE ? ESCAPE '\'
             AND (? IS NULL OR b.id = ?) AND (? IS NULL OR p.id = ?)
             AND (? IS NULL OR m.created_at < ? OR (m.created_at = ? AND m.id < ?))
           ORDER BY m.created_at DESC, m.id DESC LIMIT ?`,
		[]any{pattern, botID, botID, projectID, projectID, cursorAt, cursorAt, cursorAt, cursorID, limit + 1},
		func(rows *sql.Rows) (evidenceRow, error) {
			var e evidenceRow
			err := rows.Scan(db.StrictDests(&e.ID, &e.BotID, &e.BotName, &e.ProjectID, &e.ProjectLabel, &e.BotDeleted, &e.TurnID, &e.Role,
				&e.RelayFrom, &e.RelayUnverified, &e.Content, &e.Source, &e.Incomplete, &e.RewoundAt, &e.CreatedAt)...)
			return e, err
		})
	if err != nil {
		writeUpstream(w, err)
		return
	}
	hasMore := int64(len(rows)) > limit
	if hasMore {
		rows = rows[:limit]
	}
	var nextCursor *string
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		c := cursorString(last.CreatedAt, last.ID)
		nextCursor = &c
	}
	out := make([]map[string]any, 0, len(rows))
	for _, e := range rows {
		content := e.Content
		truncated := utf8.RuneCountInString(content) > evidenceContentLimit
		if truncated {
			content = string([]rune(content)[:evidenceContentLimit])
		}
		out = append(out, map[string]any{
			"id": e.ID, "bot_id": e.BotID, "bot_name": e.BotName, "project_id": e.ProjectID,
			"project_label": e.ProjectLabel, "bot_deleted": e.BotDeleted, "turn_id": e.TurnID,
			"role": e.Role, "relay_from": e.RelayFrom, "relay_unverified": e.RelayUnverified,
			"content": content, "source": e.Source, "incomplete": e.Incomplete,
			"rewound_at": e.RewoundAt, "created_at": e.CreatedAt, "truncated": truncated,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out, "has_more": hasMore, "next_cursor": nextCursor})
}

func parseCursor(s string) ([]string, error) {
	if len(s) > 512 {
		return nil, errors.New("cursor too long")
	}
	var c []string
	if rejection := axumjson.Parse([]byte(s), &c); rejection.Status != 0 {
		return nil, errors.New(rejection.Message)
	}
	if len(c) != 2 {
		return nil, errors.New("cursor arity")
	}
	return c, nil
}

func cursorString(createdAt, id string) string {
	b, _ := json.Marshal([]string{createdAt, id})
	return string(b)
}

type assignment struct {
	ID                 string
	TargetBotID        string
	ClientRequestID    string
	TurnID             *string
	Status             string
	Text               string
	Delivery           *string
	Result             *string
	Error              *string
	Attempts           int64
	BusyRounds         int64
	NextAttemptAt      *string
	RequestID          *string
	CreatedAt          string
	UpdatedAt          string
	CompletedAt        *string
	TurnStatus         *string
	EvidenceComplete   *int64
	ReviewedAt         *string
	ReviewedBy         *string
	ReviewDecision     *string
	ReviewReason       *string
	FollowupAssignment *string
	FollowUpOf         *string
	LegacyClosed       int64
	OwnershipJSON      *string
	ExpectsReview      int64
	ResumeAt           *string
	QuotaRetries       int64
	TurnError          *string
	ReviewRole         *string
	ConflictSince      *string
}

const assignmentCols = `id, target_bot_id, client_request_id, turn_id, status, text, delivery, result, error, attempts, busy_rounds, next_attempt_at, request_id, created_at, updated_at, completed_at, turn_status, evidence_complete, reviewed_at, reviewed_by, review_decision, review_reason, followup_assignment_id, follow_up_of, legacy_closed, ownership_json, expects_review, resume_at, quota_retries, turn_error, review_role, conflict_since`

func scanAssignment(rows *sql.Rows) (assignment, error) {
	var a assignment
	err := rows.Scan(db.StrictDests(&a.ID, &a.TargetBotID, &a.ClientRequestID, &a.TurnID, &a.Status, &a.Text, &a.Delivery, &a.Result, &a.Error, &a.Attempts, &a.BusyRounds, &a.NextAttemptAt, &a.RequestID, &a.CreatedAt, &a.UpdatedAt, &a.CompletedAt, &a.TurnStatus, &a.EvidenceComplete, &a.ReviewedAt, &a.ReviewedBy, &a.ReviewDecision, &a.ReviewReason, &a.FollowupAssignment, &a.FollowUpOf, &a.LegacyClosed, &a.OwnershipJSON, &a.ExpectsReview, &a.ResumeAt, &a.QuotaRetries, &a.TurnError, &a.ReviewRole, &a.ConflictSince)...)
	return a, err
}

func (a assignment) open() bool {
	return slices.Contains(openStates, a.Status)
}

func (a assignment) json() map[string]any {
	var evidence any
	if a.EvidenceComplete != nil {
		evidence = *a.EvidenceComplete != 0
	}
	ownership := []string{}
	if a.OwnershipJSON != nil {
		var o []string
		if err := json.Unmarshal([]byte(*a.OwnershipJSON), &o); err == nil && o != nil {
			ownership = o
		}
	}
	reviewRole := "responder"
	if a.ReviewRole != nil {
		reviewRole = *a.ReviewRole
	}
	kind := "task"
	if a.ExpectsReview == 0 {
		kind = "notice"
	}
	return map[string]any{
		"id": a.ID, "target_bot_id": a.TargetBotID, "client_request_id": a.ClientRequestID,
		"turn_id": a.TurnID, "status": a.Status, "text": a.Text, "delivery": a.Delivery,
		"result": a.Result, "error": a.Error, "attempts": a.Attempts, "busy_rounds": a.BusyRounds,
		"next_attempt_at": a.NextAttemptAt, "request_id": a.RequestID, "created_at": a.CreatedAt,
		"updated_at": a.UpdatedAt, "completed_at": a.CompletedAt, "turn_status": a.TurnStatus,
		"evidence_complete": evidence, "open": a.open(), "awaiting_review": a.Status == "awaiting_review",
		"review": map[string]any{
			"decision": a.ReviewDecision, "by": a.ReviewedBy, "at": a.ReviewedAt,
			"reason": a.ReviewReason, "followup_assignment_id": a.FollowupAssignment,
		},
		"follow_up_of": a.FollowUpOf, "legacy_closed": a.LegacyClosed != 0, "ownership": ownership,
		"review_role": reviewRole, "kind": kind, "expects_review": a.ExpectsReview != 0,
		"resume_at": a.ResumeAt, "quota_retries": a.QuotaRetries, "turn_error": a.TurnError,
		"conflict_since": a.ConflictSince,
	}
}

func assignmentList(w http.ResponseWriter, r *http.Request) {
	var beforePtr, statusPtr *string
	var limitPtr *int64
	if !axumbody.Query(w, r, axumjson.Option("before", &beforePtr), axumjson.OptionI64("limit", &limitPtr), axumjson.Option("status", &statusPtr)) {
		return
	}
	d, ok := bound(w)
	if !ok {
		return
	}
	var cursor []string
	if beforePtr != nil {
		c, err := parseCursor(*beforePtr)
		if err != nil {
			writeBad(w, "invalid assignment cursor")
			return
		}
		cursor = c
	}
	limit := int64(200)
	if limitPtr != nil {
		limit = min(max(*limitPtr, 1), 500)
	}
	raw := ""
	if statusPtr != nil {
		raw = *statusPtr
	}
	statusSQL, statusArgs, valid := statusFilter(strings.TrimSpace(raw))
	if !valid {
		writeBad(w, fmt.Sprintf("status must be `open` or one of %s", quotedList(assignmentStates)))
		return
	}
	var cursorAt, cursorID any
	if cursor != nil {
		cursorAt, cursorID = cursor[0], cursor[1]
	}
	args := append([]any{supervisorID}, statusArgs...)
	args = append(args, cursorAt, cursorAt, cursorAt, cursorID, limit+1)
	rows, err := listRows(r.Context(), d,
		`SELECT `+assignmentCols+` FROM supervisor_assignments WHERE supervisor_id = ? `+statusSQL+`
          AND (? IS NULL OR created_at < ? OR (created_at = ? AND id < ?))
          ORDER BY created_at DESC, id DESC LIMIT ?`,
		args, scanAssignment)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	hasMore := int64(len(rows)) > limit
	if hasMore {
		rows = rows[:limit]
	}
	var nextCursor *string
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		c := cursorString(last.CreatedAt, last.ID)
		nextCursor = &c
	}
	out := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		out = append(out, a.json())
	}
	var status any
	if raw != "" {
		status = strings.TrimSpace(raw)
	}
	writeJSON(w, http.StatusOK, map[string]any{"assignments": out, "has_more": hasMore, "next_cursor": nextCursor, "limit": limit, "status": status})
}

func statusFilter(raw string) (string, []any, bool) {
	switch raw {
	case "":
		return "", nil, true
	case "open":
		return "AND status IN (" + placeholders(len(openStates)) + ")", toAny(openStates), true
	}
	if slices.Contains(assignmentStates, raw) {
		return "AND status = ?", []any{raw}, true
	}
	return "", nil, false
}

func assignmentDetail(w http.ResponseWriter, r *http.Request) {
	if !axumbody.Path(w, r, "id") {
		return
	}
	d, ok := bound(w)
	if !ok {
		return
	}
	id := r.PathValue("id")
	rows, err := listRows(r.Context(), d, `SELECT `+assignmentCols+` FROM supervisor_assignments WHERE id = ?`, []any{id}, scanAssignment)
	if err != nil {
		writeUpstream(w, err)
		return
	}
	if len(rows) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "what": "assignment"})
		return
	}
	a := rows[0]
	reviews, err := listRows(r.Context(), d,
		`SELECT id, decision, from_status, to_status, actor, source, reason, evidence, followup_assignment_id, created_at FROM supervisor_reviews WHERE assignment_id = ? ORDER BY created_at ASC`,
		[]any{a.ID},
		func(rows *sql.Rows) (map[string]any, error) {
			var id, decision, from, to, actor, source, createdAt string
			var reason, evidence, followup *string
			err := rows.Scan(db.StrictDests(&id, &decision, &from, &to, &actor, &source, &reason, &evidence, &followup, &createdAt)...)
			return map[string]any{
				"id": id, "decision": decision, "from_status": from, "to_status": to,
				"actor": actor, "source": source, "reason": reason, "evidence": evidence,
				"followup_assignment_id": followup, "created_at": createdAt,
			}, err
		})
	if err != nil {
		writeUpstream(w, err)
		return
	}
	out := a.json()
	out["reviews"] = reviews
	writeJSON(w, http.StatusOK, out)
}

func bound(w http.ResponseWriter) (*sql.DB, bool) {
	d := deps.DB()
	if d == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable", "message": "唯讀資料庫尚未綁定"})
		return nil, false
	}
	return d, true
}

func listRows[T any](ctx context.Context, d *sql.DB, query string, args []any, scan func(*sql.Rows) (T, error)) ([]T, error) {
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func writeBad(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": msg})
}

func writeUpstream(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream", "message": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.MarshalSorted(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

func toAny(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

func quotedList(list []string) string {
	parts := make([]string, len(list))
	for i, s := range list {
		parts[i] = `"` + s + `"`
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
