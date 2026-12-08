package screen

import "testing"

func TestGrokLimitHitLineOnlyMatchesALineThatStartsWithTheNotice(t *testing.T) {
	for line, want := range map[string]string{
		"┃  Turn failed: Request failed (402): Grok Build usage balance exhausted": "Turn failed: Request failed (402): Grok Build usage balance exhausted",
		"┃  You hit your weekly limit.":                                            "You hit your weekly limit.",
		"You've hit your usage limit":                                              "You've hit your usage limit",
		"  │ You hit your session limit · resets 5pm":                              "You hit your session limit · resets 5pm",
	} {
		if got, ok := GrokLimitHitLine(line); !ok || got != want {
			t.Fatal(line, got, ok)
		}
	}
	for _, line := range []string{
		`src/x.rs: "You hit your weekly limit."`,
		"To check your usage limit, run /usage.",
		"You hit your weekly limit again",
		"You hit your very very very long limit.",
		"Request failed (402): usage balance exhausted",
	} {
		if got, ok := GrokLimitHitLine(line); ok {
			t.Fatal(line, got)
		}
	}
}
