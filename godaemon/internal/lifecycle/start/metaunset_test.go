package start

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func TestChildIdentityUnsetLine(t *testing.T) {
	if got := childIdentityUnsetLine(db.Bot{}); got != "unset AM_CHILD_OF\n" {
		t.Fatalf("member bot line = %q", got)
	}
	if got := childIdentityUnsetLine(db.Bot{ManagedBy: "child"}); got != "" {
		t.Fatalf("child bot must keep its identity, got %q", got)
	}
}

func TestClaudeEnvUnsetLineMetaBot(t *testing.T) {
	model := muse.APIModelID
	line := claudeEnvUnsetLine(db.Bot{Kind: "muse-claude", Model: &model}, nil)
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
	if got := claudeEnvUnsetLine(db.Bot{Kind: "claude", Model: &model}, nil); got != "" {
		t.Fatalf("native claude needs no unset line, got %q", got)
	}
	if got := claudeEnvUnsetLine(db.Bot{Kind: "codex"}, nil); got != "" {
		t.Fatalf("non-claude kinds need no line, got %q", got)
	}
}

func TestClaudeEnvUnsetLineKeepsOwnProxyHeader(t *testing.T) {
	model := muse.APIModelID
	line := claudeEnvUnsetLine(db.Bot{Kind: "muse-claude", Model: &model}, map[string]any{"ANTHROPIC_CUSTOM_HEADERS": "X-AM-Meta-Proxy: b:t"})
	if strings.Contains(line, "ANTHROPIC_CUSTOM_HEADERS") {
		t.Fatalf("the proxy auth header set by the daemon must survive: %q", line)
	}
	if !strings.Contains(line, "ANTHROPIC_API_KEY") {
		t.Fatalf("other inherited keys must still be unset: %q", line)
	}
}
