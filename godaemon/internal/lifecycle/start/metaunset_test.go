package start

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func TestClaudeEnvUnsetLineMetaBot(t *testing.T) {
	model := muse.APIModelID
	line := claudeEnvUnsetLine(db.Bot{Kind: "muse-claude", Model: &model})
	for _, bad := range muse.AnthropicBadEnvKeys {
		if !strings.Contains(line, bad) {
			t.Fatalf("meta line must unset %s: %q", bad, line)
		}
	}
	for _, ours := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL"} {
		if strings.Contains(line, ours) {
			t.Fatalf("meta line must not unset our own %s: %q", ours, line)
		}
	}
}

func TestClaudeEnvUnsetLinePlanBotConditional(t *testing.T) {
	model := "sonnet"
	if got := claudeEnvUnsetLine(db.Bot{Kind: "claude", Model: &model}); got != "" {
		t.Fatalf("native claude needs no unset line, got %q", got)
	}
	if got := claudeEnvUnsetLine(db.Bot{Kind: "codex"}); got != "" {
		t.Fatalf("non-claude kinds need no line, got %q", got)
	}
}
