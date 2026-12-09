package health

import "testing"

func ev(kind string, payload map[string]any) Route {
	return RouteEvent(kind, payload, nil)
}

func responderHealth(s string) map[string]any {
	return map[string]any{
		"manager_health":   map[string]any{"status": "healthy"},
		"responder_health": map[string]any{"status": s},
	}
}

func TestTheRoutingTableSendsBotBusinessToTheResponderAndSystemFaultsToPatrol(t *testing.T) {
	empty := map[string]any{}
	for _, kind := range []string{"approval_requested", "mission_question", "mission_created", "mission_answered", "mission_resumed", "mission_identity_switch", "mission_paused", "mission_cancelled", "mission_next"} {
		if got := ev(kind, empty); got != (Route{RoleResponder, true}) {
			t.Errorf("%s = %+v", kind, got)
		}
	}
	if got := ev("assignment_completed", map[string]any{"needs_review": true}); got != (Route{RoleResponder, true}) {
		t.Errorf("assignment_completed = %+v", got)
	}
	if got := RouteEvent("assignment_failed", map[string]any{"needs_review": true}, strp("patrol")); got != (Route{RolePatrol, true}) {
		t.Errorf("assignment_failed under patrol review = %+v, want patrol", got)
	}
	for _, kind := range []string{"assignment_noticed", "assignment_queued", "assignment_quota_blocked", "assignment_quota_resumed", "judge_report_evidence"} {
		if got := RouteEvent(kind, empty, nil); got != (Route{RoleResponder, false}) {
			t.Errorf("%s = %+v, want responder without wake", kind, got)
		}
		if got := RouteEvent(kind, empty, strp("patrol")); got.Role != RolePatrol {
			t.Errorf("%s under patrol review = %+v", kind, got)
		}
	}
	if got := RouteEvent("assignment_undeliverable", empty, nil); got != (Route{RoleResponder, true}) {
		t.Errorf("assignment_undeliverable = %+v", got)
	}
	if got := RouteEvent("assignment_undeliverable", empty, strp("patrol")); got != (Route{RolePatrol, true}) {
		t.Errorf("assignment_undeliverable under patrol review = %+v", got)
	}
	for _, kind := range []string{"incident_opened", "bot_restart_failed", "supervisor_restart_retry", "responder_watchdog_gave_up", "ops_alert", "brand_new_kind"} {
		if got := ev(kind, empty); got != (Route{RolePatrol, true}) {
			t.Errorf("%s = %+v, want patrol with wake", kind, got)
		}
	}
	if got := ev("watchdog_gave_up", empty); got != (Route{RoleResponder, true}) {
		t.Errorf("watchdog_gave_up = %+v", got)
	}
	exhausted := map[string]any{"incident": map[string]any{"kind": "notify_exhausted"}}
	if got := ev("incident_opened", exhausted); got != (Route{RoleResponder, true}) {
		t.Errorf("incident_opened exhausted = %+v", got)
	}
	if got := ev("incident_resolved", exhausted); got != (Route{RoleResponder, false}) {
		t.Errorf("incident_resolved exhausted = %+v", got)
	}
	if got := ev("incident_opened", map[string]any{"incident": map[string]any{"kind": "host_disconnected"}}); got.Role != RolePatrol {
		t.Errorf("incident_opened host_disconnected = %+v", got)
	}
	if got := ev("incident_resolved", empty); got != (Route{RolePatrol, false}) {
		t.Errorf("incident_resolved = %+v, want patrol without wake", got)
	}
	if ev("health_changed", map[string]any{"manager_health": map[string]any{"status": "healthy"}}).Wake {
		t.Error("a healthy manager alone does not wake anyone")
	}
	if !ev("health_changed", map[string]any{"manager_health": map[string]any{"status": "degraded"}}).Wake {
		t.Error("a degraded manager wakes patrol")
	}
	if got := ev("health_changed", responderHealth("degraded")); got != (Route{RolePatrol, true}) {
		t.Errorf("degraded responder = %+v", got)
	}
	if ev("health_changed", responderHealth("healthy")).Wake {
		t.Error("a healthy responder alone does not wake")
	}
	if got := ev("bot_request", map[string]any{"to_role": "patrol", "wake": false}); got != (Route{RolePatrol, false}) {
		t.Errorf("bot_request to patrol without wake = %+v", got)
	}
	if got := ev("bot_request", empty); got != (Route{RoleResponder, true}) {
		t.Errorf("bot_request default = %+v", got)
	}
	if got := ev("deploy_waiting", map[string]any{"wake": true}); got != (Route{RolePatrol, true}) {
		t.Errorf("deploy_waiting wake = %+v", got)
	}
	if got := ev("deploy_waiting", map[string]any{"wake": false}); got != (Route{RolePatrol, false}) {
		t.Errorf("deploy_waiting no wake = %+v", got)
	}
	if got := ev("deploy_waiting", empty); got != (Route{RolePatrol, true}) {
		t.Errorf("deploy_waiting default = %+v", got)
	}
}

func TestOpsAlertOnlyChangesRecipientWhenToRoleIsExplicit(t *testing.T) {
	if got := ev("ops_alert", map[string]any{}); got != (Route{RolePatrol, true}) {
		t.Errorf("default = %+v", got)
	}
	if got := ev("ops_alert", map[string]any{"to_role": "responder"}); got != (Route{RoleResponder, true}) {
		t.Errorf("explicit responder = %+v", got)
	}
	if got := ev("ops_alert", map[string]any{"to_role": "unknown"}); got != (Route{RolePatrol, true}) {
		t.Errorf("unknown to_role = %+v", got)
	}
}

func TestAnUnknownKindGoesToPatrolAndWakesIt(t *testing.T) {
	if got := ev("some_future_kind", nil); got != (Route{RolePatrol, true}) {
		t.Errorf("unknown kind = %+v", got)
	}
}

func TestAHealthChangeWithAnEmptyStatusStringIsNotDefaulted(t *testing.T) {
	got := ev("health_changed", map[string]any{"manager_health": map[string]any{"status": ""}})
	if !got.Wake {
		t.Error("an empty status is present, so it is not the healthy default and wakes patrol")
	}
}

func TestParseRoleTrimsAndRejectsUnknownNames(t *testing.T) {
	if r, ok := ParseRole("  responder\n"); !ok || r != RoleResponder {
		t.Errorf("ParseRole(responder) = %v, %v", r, ok)
	}
	if _, ok := ParseRole("Patrol"); ok {
		t.Error("role names are case sensitive")
	}
}
