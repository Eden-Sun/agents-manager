package hookproc

import (
	"testing"
	"time"
)

func TestACodexTurnClearsTheLimitOnItsOwnAccountOnly(t *testing.T) {
	const session, native = "sess-codex-limit", "turn-native-limit"
	e := codexOrderSetup(t, session, native)
	e.sendAt("x", "codex", `{"type":"agent-turn-complete","thread-id":"`+session+`","turn-id":"`+native+`","input-messages":["hello codex"],"last-assistant-message":"done"}`, e.ago(-time.Second))
	if !e.log.has("codex_limit x") {
		t.Fatal("a codex reply clears the limit through the bot's own key", e.log.all())
	}
	for _, c := range e.log.all() {
		if c == "clear_limit x" {
			t.Fatal("a codex reply must not take the grok success-at path", e.log.all())
		}
	}
}
