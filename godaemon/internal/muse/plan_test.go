package muse

import (
	"strings"
	"testing"
)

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
	if got, want := PlanBlockedMessage(restricted, " muse-wonder-1.0 "), "拒絕：目前方案（Muse Code Everyday Usage）不能用 muse-wonder-1.0；目前方案可用：muse-ember-1.1"; got != want {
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
	if got := PlanBlockedDefaultMessage("Muse Code Everyday Usage", "muse-wonder-1.0"); got != "拒絕：目前方案（Muse Code Everyday Usage）不能用預設模型 muse-wonder-1.0，請先選一個可用的模型；目前方案可用：muse-ember-1.1" {
		t.Fatalf("default message = %q", got)
	}
}

func TestModelArgsValuesForms(t *testing.T) {
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"--model", "muse-wonder-1.0"}, []string{"muse-wonder-1.0"}},
		{[]string{"--model=muse-wonder-1.0"}, []string{"muse-wonder-1.0"}},
		{[]string{"-m", "muse-wonder-1.0"}, []string{"muse-wonder-1.0"}},
		{[]string{"-m=muse-wonder-1.0"}, []string{"muse-wonder-1.0"}},
		{[]string{"-mmuse-wonder-1.0"}, []string{"muse-wonder-1.0"}},
		{[]string{"--model"}, nil},
		{[]string{"--", "--model", "muse-wonder-1.0"}, nil},
		{[]string{"--reasoning-effort", "high"}, nil},
	}
	for _, tc := range cases {
		if got := ModelArgsValues(tc.args); len(got) != len(tc.want) || (len(got) > 0 && got[0] != tc.want[0]) {
			t.Errorf("ModelArgsValues(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestArgsOverrideRefusal(t *testing.T) {
	const restricted = "Muse Code Everyday Usage"
	if msg := ArgsOverrideRefusal(restricted, "", []string{"--model", "muse-wonder-1.0"}); !strings.Contains(msg, "不能用 muse-wonder-1.0") {
		t.Fatalf("blocked override refused: %q", msg)
	}
	if msg := ArgsOverrideRefusal(restricted, "", []string{"--model=muse-ember-1.1"}); msg != "" {
		t.Fatalf("allowed override passes: %q", msg)
	}
	if msg := ArgsOverrideRefusal(restricted, "muse-ember-1.1", []string{"-m", "muse-ember-1.1"}); msg != "" {
		t.Fatalf("override matching the configured model passes: %q", msg)
	}
	if msg := ArgsOverrideRefusal("Some Other Plan", "", []string{"--model", "muse-wonder-1.0"}); msg != "" {
		t.Fatalf("unrestricted plan allows any override: %q", msg)
	}
	if msg := ArgsOverrideRefusal("Some Other Plan", "model-a", []string{"--model", "model-b"}); !strings.Contains(msg, "衝突") {
		t.Fatalf("override conflicting with the configured model refused: %q", msg)
	}
	if msg := ArgsOverrideRefusal(restricted, "muse-ember-1.1", []string{"--model", "muse-ember-1.1", "--", "--model", "muse-wonder-1.0"}); msg != "" {
		t.Fatalf("args after -- are not flags: %q", msg)
	}
}

func TestPlanStartRefusal(t *testing.T) {
	const restricted = "Muse Code Everyday Usage"
	if msg := PlanStartRefusal(restricted, true, "muse-wonder-1.0", "muse-ember-1.1"); !strings.Contains(msg, "不能用 muse-wonder-1.0") {
		t.Fatalf("explicit blocked model refused: %q", msg)
	}
	if msg := PlanStartRefusal(restricted, true, "", "muse-wonder-1.0"); !strings.Contains(msg, "不能用預設模型 muse-wonder-1.0") {
		t.Fatalf("blocked cached default refused: %q", msg)
	}
	if msg := PlanStartRefusal(restricted, true, "muse-ember-1.1", "muse-wonder-1.0"); msg != "" {
		t.Fatalf("allowed explicit model wins over cached default: %q", msg)
	}
	if msg := PlanStartRefusal(restricted, false, "muse-wonder-1.0", ""); msg != "" {
		t.Fatalf("unknown plan never refuses: %q", msg)
	}
	if msg := PlanStartRefusal(restricted, true, "", ""); msg != "" {
		t.Fatalf("missing cached default stays permitted: %q", msg)
	}
}

func TestQuotaFromUsageStampsPlanObservation(t *testing.T) {
	text := `{"allowance":{"tier":"Muse Code Everyday Usage","window":{"usedPercent":10},"asOfMs":1767225600000}}`
	q := QuotaFromUsage(text)
	if q == nil || q.Plan == nil {
		t.Fatal("usage with a tier must carry the plan")
	}
	if q.PlanObservedAt == nil || *q.PlanObservedAt != q.UpdatedAt {
		t.Fatalf("plan observation must be stamped with the usage time: %v vs %q", q.PlanObservedAt, q.UpdatedAt)
	}
	q2 := QuotaFromUsage(`{"allowance":{"window":{"usedPercent":10}}}`)
	if q2 == nil {
		t.Fatal("usage without a tier still parses")
	}
	if q2.PlanObservedAt != nil {
		t.Fatal("no tier means no plan observation stamp")
	}
}
