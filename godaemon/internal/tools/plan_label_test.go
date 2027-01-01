package tools

import "testing"

func TestTheClaudePlanLabelReadsPlanTierFirstAndKeepsUnknownStrings(t *testing.T) {
	s := func(v string) *string { return &v }
	cases := []struct {
		sub, tier *string
		want      string
	}{
		{s("max"), s("max_5x"), "Max 5x"},
		{s("max"), s("default_claude_max_20x"), "Max 20x"},
		{s("ultra"), nil, "Ultra"},
		{s("team"), nil, "Team"},
		{s("max"), s("galaxy_brain"), "galaxy_brain"},
		{s("team"), s("other"), "Team"},
		{s("team"), s(" Other "), "Team"},
		{s("max"), s(""), "Max"},
	}
	for _, c := range cases {
		got := ClaudePlanLabel(c.sub, c.tier)
		if got == nil || *got != c.want {
			t.Errorf("ClaudePlanLabel(%v,%v) = %v, want %s", c.sub, c.tier, got, c.want)
		}
	}
	if ClaudePlanLabel(nil, nil) != nil {
		t.Error("no plan")
	}
	if got := ClaudePlanLabel(nil, s("other")); got != nil {
		t.Errorf("a tier of other names no plan: %v", *got)
	}
	_, _, plan := ReadLoginAnswer("claude", `{"loggedIn":true,"subscriptionType":"max","planTier":"max_5x"}`)
	if plan == nil || *plan != "Max 5x" {
		t.Fatalf("read_login_answer plan = %v", plan)
	}
	_, _, plan = ReadLoginAnswer("claude", `{"loggedIn":true,"subscriptionType":"  ","planTier":""}`)
	if plan != nil {
		t.Fatalf("blank strings are absent: %v", plan)
	}
	_, _, plan = ReadLoginAnswer("claude", `{"loggedIn":true,"subscriptionType":"team","planTier":"other"}`)
	if plan == nil || *plan != "Team" {
		t.Fatalf("a team account reads %v", plan)
	}
}
