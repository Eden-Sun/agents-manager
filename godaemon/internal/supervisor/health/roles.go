package health

import "strings"

type Role int

const (
	RolePatrol Role = iota
	RoleResponder
)

func (r Role) AsStr() string {
	if r == RolePatrol {
		return "patrol"
	}
	return "responder"
}

func ParseRole(s string) (Role, bool) {
	switch strings.TrimSpace(s) {
	case "patrol":
		return RolePatrol, true
	case "responder":
		return RoleResponder, true
	}
	return 0, false
}

type Route struct {
	Role Role
	Wake bool
}

func RouteEvent(kind string, payload map[string]any, reviewRole *string) Route {
	if r, ok := knownRoute(kind, payload, reviewRole); ok {
		return r
	}
	return Route{Role: RolePatrol, Wake: true}
}

func knownRoute(kind string, payload map[string]any, reviewRole *string) (Route, bool) {
	reviewer := RoleResponder
	if reviewRole != nil {
		if r, ok := ParseRole(*reviewRole); ok {
			reviewer = r
		}
	}
	needsReviewNotFalse := true
	if nr, ok := boolAt(payload, "needs_review"); ok && !nr {
		needsReviewNotFalse = false
	}
	toRole := func(def Role) Role {
		if r, ok := roleAt(payload, "to_role"); ok {
			return r
		}
		return def
	}
	wakeOr := func(def bool) bool {
		if w, ok := boolAt(payload, "wake"); ok {
			return w
		}
		return def
	}
	switch kind {
	case "bot_request":
		return Route{Role: toRole(RoleResponder), Wake: wakeOr(true)}, true
	case "assignment_completed", "assignment_failed":
		return Route{Role: reviewer, Wake: needsReviewNotFalse}, true
	case "judge_report_evidence":
		return Route{Role: reviewer, Wake: false}, true
	case "assignment_undeliverable":
		return Route{Role: reviewer, Wake: true}, true
	case "assignment_noticed", "assignment_queued", "assignment_quota_blocked", "assignment_quota_resumed":
		return Route{Role: reviewer, Wake: false}, true
	case "approval_requested":
		return Route{Role: toRole(RoleResponder), Wake: true}, true
	case "mission_created", "mission_question", "mission_answered", "mission_resumed",
		"mission_identity_switch", "mission_paused", "mission_cancelled", "mission_next":
		return Route{Role: RoleResponder, Wake: true}, true
	case "watchdog_gave_up":
		return Route{Role: RoleResponder, Wake: true}, true
	case "inbox_gave_up":
		return Route{Role: toRole(RolePatrol), Wake: true}, true
	case "incident_opened", "incident_resolved":
		if strAtPath(payload, "incident", "kind") == KindNotifyExhausted {
			return Route{Role: RoleResponder, Wake: kind == "incident_opened"}, true
		}
		if strAtPath(payload, "incident", "kind") == KindRoleUnavailable {
			to := RolePatrol
			if broken, ok := ParseRole(strAtPath(payload, "incident", "resource")); ok && broken == RolePatrol {
				to = RoleResponder
			}
			return Route{Role: to, Wake: kind == "incident_opened"}, true
		}
		if kind == "incident_opened" {
			return Route{Role: RolePatrol, Wake: true}, true
		}
		return Route{Role: RolePatrol, Wake: false}, true
	case "responder_watchdog_gave_up", "responder_bot_missing", "bot_restart_failed", "intent_failed",
		"supervisor_restart_retry", "agm_cli_stale", "bot_shim_stale", "pane_unowned", "pane_orphaned",
		"judge_stuck_screen", "judge_same_work", "child_retire_refused", "persona_changed", "bot_lost":
		return Route{Role: RolePatrol, Wake: true}, true
	case "ops_alert":
		return Route{Role: toRole(RolePatrol), Wake: true}, true
	case "deploy_waiting", "release_triage_notice":
		return Route{Role: RolePatrol, Wake: wakeOr(true)}, true
	case "health_changed":
		status := strDefault(payload, "unknown", "manager_health", "status")
		responder := strDefault(payload, "healthy", "responder_health", "status")
		return Route{Role: RolePatrol, Wake: status != "healthy" || responder != "healthy"}, true
	}
	return Route{}, false
}

func strDefault(p map[string]any, def string, keys ...string) string {
	v, ok := valueAtPath(p, keys...)
	if !ok {
		return def
	}
	s, ok := v.(string)
	if !ok {
		return def
	}
	return s
}

func valueAtPath(p map[string]any, keys ...string) (any, bool) {
	var cur any = p
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[k]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func strAtPath(p map[string]any, keys ...string) string {
	v, _ := valueAtPath(p, keys...)
	s, _ := v.(string)
	return s
}

func boolAt(p map[string]any, keys ...string) (bool, bool) {
	v, ok := valueAtPath(p, keys...)
	if !ok {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}

func roleAt(p map[string]any, keys ...string) (Role, bool) {
	v, ok := valueAtPath(p, keys...)
	if !ok {
		return 0, false
	}
	s, ok := v.(string)
	if !ok {
		return 0, false
	}
	return ParseRole(s)
}
