package start

import "testing"

func TestHistoryRuleOnlyForNonClaudeManagersAndSpecialists(t *testing.T) {
	s := func(v string) *string { return &v }
	cases := []struct {
		kind string
		role *string
		want bool
	}{
		{"agy", s("manager"), true},
		{"codex", s("specialist"), true},
		{"muse", s("manager"), true},
		{"claude", s("manager"), false},
		{"muse-claude", s("specialist"), false},
		{"agy", s("executor"), false},
		{"agy", s("advisor"), false},
		{"agy", nil, false},
	}
	for _, c := range cases {
		text, ok := HistoryRuleSection(c.kind, c.role)
		if ok != c.want || (ok && text != historyRuleText) {
			t.Fatalf("%s/%v: ok=%v", c.kind, c.role, ok)
		}
	}
}
