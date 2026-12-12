package supapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/patrol"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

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
	var allPtr, rolePtr *string
	var limitPtr *int64
	if rej := axumjson.DecodeQuery(r, axumjson.Option("all", &allPtr), axumjson.OptionI64("limit", &limitPtr), axumjson.Option("role", &rolePtr)); rej.Status != 0 {
		return nil, &bodyRejection{status: rej.Status, message: rej.Message}
	}
	if rt.Store == nil || rt.Reads == nil {
		return nil, notWired("store")
	}
	limit := int64(200)
	if limitPtr != nil {
		limit = *limitPtr
	}
	limit = clamp(limit, 1, 1000)
	all := truthy(allPtr)
	var role *store.Role
	if raw, ok := trimmedNonEmpty(rolePtr); ok {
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
		out = append(out, patrol.InboxEventJSON(e))
	}
	return out
}

func getMaintenanceSafety(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	var excludePtr, approvalPtr, ownerPtr *string
	if rej := axumjson.DecodeQuery(r, axumjson.Option("exclude", &excludePtr), axumjson.Option("approval", &approvalPtr), axumjson.Option("owner", &ownerPtr)); rej.Status != 0 {
		return nil, &bodyRejection{status: rej.Status, message: rej.Message}
	}
	if rt.Maintenance == nil {
		return nil, notWired("maintenance")
	}
	exclude := []string{}
	for _, id := range strings.Split(deref(excludePtr), ",") {
		id = strings.TrimSpace(id)
		if id != "" && !contains(exclude, id) {
			exclude = append(exclude, id)
		}
	}
	var approval, owner *string
	if v, ok := trimmedNonEmpty(approvalPtr); ok {
		approval = &v
	}
	if v, ok := trimmedNonEmpty(ownerPtr); ok {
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
