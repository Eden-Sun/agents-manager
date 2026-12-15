package delivery

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const claude347AutoModeBlockedScreen = "⏺ Auto mode could not check some actions Claude tried, so they did not run: Edit (2 calls). To run them, try again or use another permission mode. [auto_mode_unchecked]\n" +
	"✻ Churned for 3s · done 8:18 AM\n" +
	"  ctrl+x o to allow once · ctrl+x y to always allow\n"

func TestClaude347AutoModeBlockedPromptIsUnreadyForDelivery(t *testing.T) {
	if !ClaudeOpenChoiceMenu(claude347AutoModeBlockedScreen) {
		t.Error("blocked prompt should read as an open choice")
	}
	eq(t, Recognizers{}.BoxState("claude", claude347AutoModeBlockedScreen), composer.BoxUnready, "blocked prompt box")
	eq(t, Recognizers{}.BoxStateWithin("claude", claude347AutoModeBlockedScreen, 24), composer.BoxUnready, "blocked prompt box within")
	quoted := claude347AutoModeBlockedScreen + "✻ Cooked for 3s · done 8:19 AM\n" +
		"────────────────────────────────\n❯\n────────────────────────────────\n"
	eq(t, Recognizers{}.BoxState("claude", quoted), composer.BoxEmpty, "quoted blocked prompt over idle composer")
}
