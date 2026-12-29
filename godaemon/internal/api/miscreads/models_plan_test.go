package miscreads

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type fakePlanReader struct{ plan string }

func (f fakePlanReader) PlanForAccount(quota.Identities, string, string, *string) (string, bool) {
	return f.plan, f.plan != ""
}

func TestDecoratePlanBlockedMarksOnlyBlockedMuseRowsAndLeavesCacheAlone(t *testing.T) {
	cached := map[string]any{
		"kind": "muse",
		"models": []map[string]any{
			{"id": "muse-ember-1.1"},
			{"id": "muse-wonder-1.0"},
		},
	}
	m := &Models{Quotas: fakePlanReader{plan: "Muse Code Everyday Usage"}}
	out := m.decoratePlanBlocked(cached, "local", "muse", nil)
	rows := out["models"].([]map[string]any)
	if _, has := rows[0]["plan_blocked"]; has {
		t.Fatalf("the allowed row must not be marked: %v", rows[0])
	}
	if rows[1]["plan_blocked"] != "Muse Code Everyday Usage" {
		t.Fatalf("the blocked row must carry plan_blocked: %v", rows[1])
	}
	orig := cached["models"].([]map[string]any)
	if _, has := orig[1]["plan_blocked"]; has {
		t.Fatalf("the cached row must stay untouched: %v", orig[1])
	}
	if got := m.decoratePlanBlocked(cached, "local", "codex", nil); got["models"].([]map[string]any)[1]["plan_blocked"] != nil {
		t.Fatal("non-muse kinds must not be decorated")
	}
	unknown := (&Models{Quotas: fakePlanReader{plan: "Some Other Plan"}}).decoratePlanBlocked(cached, "local", "muse", nil)
	if unknown["models"].([]map[string]any)[1]["plan_blocked"] != nil {
		t.Fatal("an unknown plan must not block anything")
	}
}
