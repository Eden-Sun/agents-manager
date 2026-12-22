package tuiprompts

import (
	"os"
	"strings"
	"testing"
)

func limitMenuFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/claude-2.1.355-limit-menu-from-binary.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUsageLimitMenuWithCursorOnStopAndWait(t *testing.T) {
	base := limitMenuFixture(t)
	for name, screen := range map[string]string{
		"fixture":   base,
		"no footer": strings.Replace(base, "  Enter to confirm · Esc to cancel\n", "", 1),
		"stop last": strings.Replace(base, "  ❯ 1. Stop and wait for limit to reset\n    2. Request more usage\n    3. Upgrade your plan\n",
			"    1. Upgrade your plan\n  ❯ 2. Stop and wait for limit to reset\n", 1),
		"described option": strings.Replace(base, "    3. Upgrade your plan\n",
			"    3. Wait here, then continue automatically shortly\n       Keep this session open; it may still pause for permission prompts.\n", 1),
	} {
		menu, ok := ParseUsageLimitMenu(screen)
		if !ok || !menu.OnStopAndWait {
			t.Errorf("%s: menu=%+v ok=%v\n%s", name, menu, ok, screen)
		}
		if !ScreenHasAnswerablePrompt(screen) {
			t.Errorf("%s: must also be seen as waiting for an answer", name)
		}
	}
}

func TestUsageLimitMenuWithCursorElsewhere(t *testing.T) {
	screen := strings.Replace(limitMenuFixture(t), "  ❯ 1. Stop and wait for limit to reset\n    2. Request more usage\n",
		"    1. Stop and wait for limit to reset\n  ❯ 2. Request more usage\n", 1)
	menu, ok := ParseUsageLimitMenu(screen)
	if !ok || menu.OnStopAndWait {
		t.Fatalf("menu=%+v ok=%v", menu, ok)
	}
}

func TestUsageLimitMenuRefuses(t *testing.T) {
	base := limitMenuFixture(t)
	composer := "\n────────────────────────────────────────\n❯ \n────────────────────────────────────────\n  ? for shortcuts\n"
	for name, screen := range map[string]string{
		"quoted in a reply":  "⏺ The menu looks like this:\n\n  What do you want to do?\n\n  ❯ 1. Stop and wait for limit to reset\n    2. Request more usage\n" + composer,
		"scrolled up":        base + "\n⏺ Back to work.\n" + composer,
		"composer below":     base + composer,
		"reply below":        base + "⏺ done\n",
		"status below":       base + "  ⏵⏵ bypass permissions on\n",
		"unknown option":     strings.Replace(base, "Upgrade your plan", "Buy 500 credits now", 1),
		"no stop option":     strings.Replace(base, "Stop and wait for limit to reset", "Upgrade your plan", 1),
		"longer stop label":  strings.Replace(base, "Stop and wait for limit to reset", "Stop and wait for limit to reset and pay", 1),
		"two cursors":        strings.Replace(base, "    2. Request", "  ❯ 2. Request", 1),
		"no cursor":          strings.Replace(base, "❯ 1. Stop", "  1. Stop", 1),
		"numbering skips":    strings.Replace(base, "2. Request", "4. Request", 1),
		"only one option":    "  What do you want to do?\n\n  ❯ 1. Stop and wait for limit to reset\n",
		"another title":      strings.Replace(base, "What do you want to do?", "What should happen?", 1),
		"title from a reply": strings.Replace(base, "  What do you want to do?", "⏺ What do you want to do?", 1),
		"empty":              "",
	} {
		if menu, ok := ParseUsageLimitMenu(screen); ok {
			t.Errorf("%s: recognised as %+v\n%s", name, menu, screen)
		}
	}
}
