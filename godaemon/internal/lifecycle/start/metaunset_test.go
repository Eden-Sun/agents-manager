package start

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func TestClaudeEnvUnsetLineMetaBot(t *testing.T) {
	model := muse.APIModelID
	line := claudeEnvUnsetLine(db.Bot{Kind: "claude", Model: &model})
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
	line := claudeEnvUnsetLine(db.Bot{Kind: "claude", Model: &model})
	if !strings.HasPrefix(line, "if [ \"${ANTHROPIC_BASE_URL:-}\" = \""+muse.MetaAPIBaseURL+"\" ]") {
		t.Fatalf("plan line must be conditional on our base URL: %q", line)
	}
	for _, k := range append(append([]string{}, muse.MetaClaudeEnvKeys...), muse.AnthropicBadEnvKeys...) {
		if !strings.Contains(line, k) {
			t.Fatalf("plan line must unset %s when ours: %q", k, line)
		}
	}
	if got := claudeEnvUnsetLine(db.Bot{Kind: "codex"}); got != "" {
		t.Fatalf("non-claude kinds need no line, got %q", got)
	}
}
