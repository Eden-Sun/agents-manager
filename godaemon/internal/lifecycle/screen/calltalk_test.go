package screen

import "testing"

func TestOnlyCallTalkLeavesTheScreen(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"no call", "⏺ 回覆\n  第二行\n", "⏺ 回覆\n  第二行\n"},
		{"start and talk", "❯ /voice call\n  ⎿  Started a call with Claude.\n\nUser (voice): 喂\n接著\n\nClaude (voice): 好\n\n❯ ", "❯ /voice call\n\n❯ "},
		{"reply after talk", "User (voice): 喂\n\n⏺ 回覆\n\nClaude (voice): 好", "⏺ 回覆\n"},
		{"call row", "⏵⏵ auto\n  ✔ Call · listening · ctrl+x h to hang up", "⏵⏵ auto"},
		{"muted call row", "⏵⏵ auto\n  ◯ Call muted · speaking", "⏵⏵ auto"},
		{"words about a call", "⏺ The Call · listening row and User (voice): are explained", "⏺ The Call · listening row and User (voice): are explained"},
	} {
		if got := withoutCallTalk(c.in); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
