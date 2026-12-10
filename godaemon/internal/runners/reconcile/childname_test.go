package reconcile

import "testing"

func TestPrefixPlusIDTail(t *testing.T) {
	for _, c := range [][3]string{
		{"agents-manager", "01M1S2SQPSYMQ8B1VQ50R963B9", "agents-manager-r963b9"},
		{"PowerTech Hub", "01M1S2SQPSYMQ8B1VQ50R963B9", "powertech-hub-r963b9"},
		{"2026 專案!!", "abcdef", "p2026-abcdef"},
		{"---", "abcdef", "b-abcdef"},
	} {
		if got := AgentName(c[0], c[1]); got != c[2] {
			t.Fatalf("AgentName(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
	n := AgentName("a-very-long-project-label-indeed-and-more", "01M1S2SQPSYMQ8B1VQ50R963B9")
	if len(n) > 24 || n[len(n)-7:] != "-r963b9" || 32-len(n) < 8 {
		t.Fatalf("long label name = %q", n)
	}
}

func TestShortChildNameDropsRedundantProjectAgentPrefixes(t *testing.T) {
	for _, c := range [][2]string{
		{"hub-dgs9j9-dev", "dev"},
		{"hub-dgs9j9-sheet", "sheet"},
		{"hub-dgs9j9-code-review", "code-review"},
		{"hub-dgs9j9-hub-kytpg9-sheet", "sheet"},
		{"hub-dgs9j9", "hub-dgs9j9"},
		{"feature-sheet", "feature-sheet"},
	} {
		if got := ShortChildName("智選hub", c[0]); got != c[1] {
			t.Fatalf("ShortChildName(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	long := "a-very-long-project-label-indeed-and-more"
	suffix := AgentName(long, "01M1S2SQPSYMQ8B1VQ50R963B9") + "-sheet"
	if got := ShortChildName(long, suffix); got != "sheet" {
		t.Fatalf("truncated slug: %q", got)
	}
}
