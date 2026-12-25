package schedules

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
)

func TestSlotLabelsOK(t *testing.T) {
	old := schedcore.Spec{Mode: "weekly", Time: "08:55", Slots: []schedcore.Slot{{Time: "08:55", Label: "早"}, {Time: "09:00", Label: "晚"}}}
	cases := []struct {
		name string
		new  schedcore.Spec
		want bool
	}{
		{"unchanged", old, true},
		{"kept slot changed to new label", schedcore.Spec{Mode: "weekly", Slots: []schedcore.Slot{{Time: "08:55", Label: "新"}, {Time: "09:00", Label: "晚"}}}, false},
		{"kept slot changed to other existing label", schedcore.Spec{Mode: "weekly", Slots: []schedcore.Slot{{Time: "08:55", Label: "晚"}, {Time: "09:00", Label: "晚"}}}, false},
		{"kept slot label cleared", schedcore.Spec{Mode: "weekly", Slots: []schedcore.Slot{{Time: "08:55", Label: ""}, {Time: "09:00", Label: "晚"}}}, false},
		{"new slot empty label", schedcore.Spec{Mode: "weekly", Slots: []schedcore.Slot{{Time: "08:55", Label: "早"}, {Time: "09:00", Label: "晚"}, {Time: "10:00", Label: ""}}}, true},
		{"new slot existing label", schedcore.Spec{Mode: "weekly", Slots: []schedcore.Slot{{Time: "08:55", Label: "早"}, {Time: "09:00", Label: "晚"}, {Time: "10:00", Label: "晚"}}}, true},
		{"new slot new label", schedcore.Spec{Mode: "weekly", Slots: []schedcore.Slot{{Time: "08:55", Label: "早"}, {Time: "09:00", Label: "晚"}, {Time: "10:00", Label: "新"}}}, false},
		{"moved slot keeps existing label", schedcore.Spec{Mode: "weekly", Slots: []schedcore.Slot{{Time: "08:55", Label: "早"}, {Time: "09:30", Label: "晚"}}}, true},
		{"moved slot new label", schedcore.Spec{Mode: "weekly", Slots: []schedcore.Slot{{Time: "08:55", Label: "早"}, {Time: "09:30", Label: "新"}}}, false},
		{"slot removed", schedcore.Spec{Mode: "weekly", Slots: []schedcore.Slot{{Time: "08:55", Label: "早"}}}, true},
	}
	for _, tc := range cases {
		if got := slotLabelsOK(old, tc.new); got != tc.want {
			t.Fatalf("%s: slotLabelsOK = %v, want %v", tc.name, got, tc.want)
		}
	}
	oldImplicit := schedcore.Spec{Mode: "daily", Time: "09:00"}
	if !slotLabelsOK(oldImplicit, schedcore.Spec{Mode: "daily", Slots: []schedcore.Slot{{Time: "09:00", Label: ""}}}) {
		t.Fatal("implicit old slot kept with empty label must pass")
	}
	if slotLabelsOK(oldImplicit, schedcore.Spec{Mode: "daily", Slots: []schedcore.Slot{{Time: "09:00", Label: "x"}}}) {
		t.Fatal("implicit old slot kept with a label must be refused")
	}
}
