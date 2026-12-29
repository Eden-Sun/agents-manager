package muse

import "testing"

func TestPlanAllowsModel(t *testing.T) {
	restricted := "Muse Code Everyday Usage"
	cases := []struct {
		name  string
		plan  string
		model string
		want  bool
	}{
		{"allowed model on the restricted plan", restricted, "muse-ember-1.1", true},
		{"other model on the restricted plan", restricted, "muse-wonder-1.0", false},
		{"trimmed and suffixed id normalizes", restricted, "  muse-wonder-1.0[xhigh] ", false},
		{"uppercase id normalizes", restricted, "MUSE-WONDER-1.0", false},
		{"empty model is not refused", restricted, "", true},
		{"unknown plan allows everything", "Some Other Plan", "muse-wonder-1.0", true},
		{"missing plan allows everything", "", "muse-wonder-1.0", true},
	}
	for _, c := range cases {
		if got := PlanAllowsModel(c.plan, c.model); got != c.want {
			t.Errorf("%s: PlanAllowsModel(%q, %q) = %v, want %v", c.name, c.plan, c.model, got, c.want)
		}
	}
	if !RestrictedPlan(restricted) || RestrictedPlan("Some Other Plan") || RestrictedPlan("") {
		t.Fatal("RestrictedPlan verdicts are wrong")
	}
	if got, want := PlanBlockedMessage(restricted, " muse-wonder-1.0 "), "拒絕：目前方案（Muse Code Everyday Usage）不能用 muse-wonder-1.0"; got != want {
		t.Fatalf("PlanBlockedMessage = %q, want %q", got, want)
	}
}

func TestDefaultModelOf(t *testing.T) {
	list := map[string]any{"models": []map[string]any{
		{"id": "muse-ember-1.1"},
		{"id": "muse-wonder-1.0", "is_default": true},
	}}
	if got := DefaultModelOf(list); got != "muse-wonder-1.0" {
		t.Fatalf("DefaultModelOf = %q, want the default row", got)
	}
	if got := DefaultModelOf(map[string]any{"models": []any{map[string]any{"id": "x"}}}); got != "" {
		t.Fatalf("no default row must be unknown, got %q", got)
	}
	if got := DefaultModelOf(nil); got != "" {
		t.Fatalf("no list must be unknown, got %q", got)
	}
	if got := PlanBlockedDefaultMessage("Muse Code Everyday Usage", "muse-wonder-1.0"); got != "拒絕：目前方案（Muse Code Everyday Usage）不能用預設模型 muse-wonder-1.0，請先選一個可用的模型" {
		t.Fatalf("default message = %q", got)
	}
}
