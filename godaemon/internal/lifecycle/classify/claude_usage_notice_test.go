package classify

import (
	"strings"
	"testing"
)

func TestClaudeUsageCreditNoticesAndUsageWarningsAreNotALimitHit(t *testing.T) {
	t.Parallel()
	rule := strings.Repeat("─", 60)
	for _, line := range []string{
		"Fast mode is on · fast mode draws from your usage credits · /fast to turn it off",
		"Fast mode draws from your usage credits",
		"Fast mode is on and draws from usage credits",
		"Fast mode draws from usage credits, even if your plan has usage left.",
		"You've used 90% of your weekly limit · resets Dec 15 at 9am (Asia/Taipei)",
		"You've reached 95% of your session limit · resets 3pm",
		"Approaching your usage limit · your usage credits won't cover the rest of this week",
		"Your usage credits won't cover this session · resets 3pm",
		"Approaching your session limit · /usage-credits to keep using Claude Code",
		"Approaching the org's monthly usage limit · /usage-credits to keep using Claude Code",
		"You're close to your session limit",
		"You're close to your weekly limit · resets Dec 15 at 9am",
	} {
		if IsQuotaLimit(line) || IsQuotaExhaustion(line) {
			t.Errorf("%q read as an exhausted quota", line)
		}
		screen := "⏺ done\n\n  ⚠ " + line + "\n" + rule + "\n❯ \n" + rule + "\n  bot | proj | Opus 5 | 5h:10%\n"
		if got, ok := APIErrorLine(screen); ok {
			t.Errorf("%q read as an API error / limit banner: %q", line, got)
		}
	}
	if !IsQuotaLimit("You've hit your weekly limit · resets Dec 15 at 9am") {
		t.Fatal("a real limit banner must still count")
	}
}
