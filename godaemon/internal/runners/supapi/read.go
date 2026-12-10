package supapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func queryString(r *http.Request, key string) *string {
	vals, ok := r.URL.Query()[key]
	if !ok || len(vals) == 0 {
		return nil
	}
	v := vals[0]
	return &v
}

func queryInt64(r *http.Request, key string) (*int64, error) {
	s := queryString(r, key)
	if s == nil {
		return nil, nil
	}
	n, err := strconv.ParseInt(*s, 10, 64)
	if err != nil {
		return nil, &bodyRejection{status: http.StatusBadRequest, message: "Failed to deserialize query string: " + key + ": invalid digit found in string"}
	}
	return &n, nil
}

func getSupervisor(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Status == nil {
		return nil, notWired("status")
	}
	return rt.Status.StatusJSON(ctx)
}

func getHealth(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Status == nil {
		return nil, notWired("status")
	}
	h, err := rt.Status.HealthSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	h["codex_kill_guard"] = rt.Status.KillGuardHealth()
	return h, nil
}

func getSanitizedState(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Status == nil {
		return nil, notWired("status")
	}
	return rt.Status.SanitizedState(ctx)
}

func getBuildInputs(_ context.Context, _ *Runtime, _ *http.Request) (map[string]any, error) {
	return policy.BuildInputsJSON(), nil
}

func getHandoff(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Reads == nil {
		return nil, notWired("store")
	}
	sup, err := store.GetOrInit(ctx, rt.Store)
	if err != nil {
		return nil, up(err)
	}
	assignments, err := store.ListAssignmentsWithOpen(ctx, rt.Store, 200)
	if err != nil {
		return nil, up(err)
	}
	open := 0
	list := make([]any, 0, len(assignments))
	for _, a := range assignments {
		if a.IsOpen() {
			open++
		}
		list = append(list, a.ToJSON())
	}
	requests, err := store.Requests(ctx, rt.Store, 100)
	if err != nil {
		return nil, up(err)
	}
	inbox, err := rt.Reads.Inbox(ctx, 100)
	if err != nil {
		return nil, up(err)
	}
	pending, err := rt.Reads.PendingCount(ctx)
	if err != nil {
		return nil, up(err)
	}
	return map[string]any{
		"summary":          strOrNil(sup.Summary),
		"summary_version":  sup.SummaryVersion,
		"updated_at":       sup.UpdatedAt,
		"requests":         requestsJSON(requests),
		"assignments":      list,
		"inbox":            inboxJSON(inbox),
		"open_assignments": open,
		"pending_count":    pending,
	}, nil
}

func getInbox(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Store == nil || rt.Reads == nil {
		return nil, notWired("store")
	}
	lim, err := queryInt64(r, "limit")
	if err != nil {
		return nil, err
	}
	limit := int64(200)
	if lim != nil {
		limit = *lim
	}
	limit = clamp(limit, 1, 1000)
	all := truthy(queryString(r, "all"))
	var role *store.Role
	if raw, ok := trimmedNonEmpty(queryString(r, "role")); ok {
		parsed, ok := store.ParseRole(raw)
		if !ok {
			return nil, bad("role must be patrol | responder")
		}
		role = &parsed
	}
	_, _ = health.Classify(ctx, rt.Store)
	events, err := store.ListFor(ctx, rt.Store, role, all, limit)
	if err != nil {
		return nil, up(err)
	}
	open, err := rt.Reads.OpenInboxCount(ctx)
	if err != nil {
		return nil, up(err)
	}
	var roleOut any
	if role != nil {
		roleOut = role.AsStr()
	}
	return map[string]any{
		"events": inboxJSON(events),
		"open":   open,
		"all":    all,
		"limit":  limit,
		"role":   roleOut,
	}, nil
}

func inboxJSON(rows []store.InboxRow) []any {
	out := make([]any, 0, len(rows))
	for _, e := range rows {
		out = append(out, inboxEventJSON(e))
	}
	return out
}

func inboxEventJSON(e store.InboxRow) map[string]any {
	var payload any
	if err := json.Unmarshal([]byte(e.PayloadJSON), &payload); err != nil {
		payload = map[string]any{}
	}
	var wake any
	if e.Wake != nil {
		wake = *e.Wake != 0
	}
	return map[string]any{
		"id":            e.ID,
		"event_key":     e.EventKey,
		"assignment_id": strOrNil(e.AssignmentID),
		"bot_id":        strOrNil(e.BotID),
		"turn_id":       strOrNil(e.TurnID),
		"kind":          e.Kind,
		"payload":       payload,
		"state":         e.State,
		"notify": map[string]any{
			"turn_id":      strOrNil(e.NotifyTurnID),
			"delivery":     strOrNil(e.NotifyDelivery),
			"attempts":     e.NotifyAttempts,
			"next_at":      strOrNil(e.NotifyNextAt),
			"error":        strOrNil(e.NotifyError),
			"delivered_at": strOrNil(e.DeliveredAt),
		},
		"role":        strOrNil(e.Role),
		"wake":        wake,
		"claimed_by":  strOrNil(e.ClaimedBy),
		"acked_by":    strOrNil(e.AckedBy),
		"merged_into": strOrNil(e.MergedInto),
		"created_at":  e.CreatedAt,
		"updated_at":  e.UpdatedAt,
	}
}

func getMaintenanceSafety(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Maintenance == nil {
		return nil, notWired("maintenance")
	}
	exclude := []string{}
	for _, id := range strings.Split(deref(queryString(r, "exclude")), ",") {
		id = strings.TrimSpace(id)
		if id != "" && !contains(exclude, id) {
			exclude = append(exclude, id)
		}
	}
	var approval, owner *string
	if v, ok := trimmedNonEmpty(queryString(r, "approval")); ok {
		approval = &v
	}
	if v, ok := trimmedNonEmpty(queryString(r, "owner")); ok {
		owner = &v
	}
	snapshot, err := rt.Maintenance.SafetyAs(ctx, exclude, approval, owner)
	if err != nil {
		return nil, err
	}
	snapshot["excluded_bot_ids"] = exclude
	return snapshot, nil
}

func requestsJSON(rows []store.Request) []any {
	out := make([]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, map[string]any{
			"id": r.ID, "source": r.Source, "source_key": strOrNil(r.SourceKey),
			"text": r.Text, "status": r.Status, "created_at": r.CreatedAt,
		})
	}
	return out
}
