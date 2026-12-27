package prompt

import (
	"os"
	"strings"
	"testing"
)

func TestCodexCompactTypesOnlyIntoAnEmptyComposerWithoutADialog(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		raw, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	idle := read("codex-0.180.0-compacted.ansi")
	placeholder := "\x1b[2mAsk Codex to do anything\x1b[0m"
	if !strings.Contains(idle, placeholder) {
		t.Fatal("fixture has no placeholder")
	}
	run := "r"
	for name, c := range map[string]struct{ screen, reason string }{
		"draft":         {strings.Replace(idle, placeholder, "a draft", 1), "composer_busy"},
		"plain draft":   {"› half a sentence\n", "composer_busy"},
		"no composer":   {"Loading…\n", "composer_unreadable"},
		"update menu":   {read("codex-0.155-update-menu.txt"), "dialog_open"},
		"migration":     {read("codex-0.157-model-migration.txt"), "dialog_open"},
		"rate limit":    {read("codex-0.157-rate-limit-switch.txt"), "dialog_open"},
		"hooks review":  {read("codex-0.169.1-hooks-review.txt"), "dialog_open"},
		"approval":      {read("codex-0.171.0-workspace-approval.txt"), "dialog_open"},
		"cwd prompt":    {read("codex-0.172-cwd-fork-prompt.txt"), "dialog_open"},
		"queued follow": {read("codex-0.171.0-queued-follow-up.txt"), "composer_busy"},
	} {
		e := newSlashEnv(t, "codex", c.screen)
		_, err := e.s.Compact(testCtx, "b", &run)
		eq(t, conflictReason(t, err), c.reason, name)
		eq(t, len(e.client.texts)+e.client.keyCount(), 0, name)
		eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM turns"), int64(0), name)
	}
	e := newSlashEnv(t, "codex", idle)
	if _, err := e.s.Compact(testCtx, "b", &run); err != nil {
		t.Fatal(err)
	}
	eq(t, e.client.texts[len(e.client.texts)-1], "/compact")
}
