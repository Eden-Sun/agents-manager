package poller

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
)

func codexPasteText() string {
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&b, "fixture line %d: 這是摺疊貼上的測試第 %d 行，用來確認 codex 會把長段貼上摺起來，不要送出\n", i, i)
	}
	return b.String()
}

func TestTheFixtureFoldsToTheLengthWeSent(t *testing.T) {
	if n := len([]rune(codexPasteText())); n != 1752 {
		t.Fatal(n)
	}
	if !strings.Contains(fx(t, "codex_folded_paste_screen.txt"), "[Pasted Content 1752 chars]") {
		t.Fatal("fixture")
	}
}

func TestACodexFoldOfOurTextIsOurs(t *testing.T) {
	if !ComposerHoldsPrompt("codex", fx(t, "codex_folded_paste_screen.txt"), codexPasteText()) {
		t.Fatal("not ours")
	}
}

func TestACodexFoldOfADifferentLengthIsNotOurs(t *testing.T) {
	scr := fx(t, "codex_folded_paste_screen.txt")
	sent := codexPasteText()
	if ComposerHoldsPrompt("codex", scr, strings.TrimRight(sent, "\n")) {
		t.Fatal("missing trailing newline")
	}
	if ComposerHoldsPrompt("codex", scr, sent+"x") {
		t.Fatal("one more char")
	}
	if ComposerHoldsPrompt("codex", strings.ReplaceAll(scr, "1752", "999"), sent) {
		t.Fatal("other fold")
	}
}

func TestTextTypedAfterOrBesideTheFoldIsNotOurs(t *testing.T) {
	scr := fx(t, "codex_folded_paste_screen.txt")
	typed := strings.Replace(scr, "[Pasted Content 1752 chars]", "[Pasted Content 1752 chars] 還要加一句", 1)
	if ComposerHoldsPrompt("codex", typed, codexPasteText()) {
		t.Fatal("typed after")
	}
	two := strings.Replace(scr, "› [Pasted Content 1752 chars]", "› [Pasted Content 1752 chars]\n  [Pasted Content 1752 chars]", 1)
	if ComposerHoldsPrompt("codex", two, codexPasteText()) {
		t.Fatal("two folds")
	}
}

func TestAMultibyteCodexFoldCountsCharactersNotBytes(t *testing.T) {
	sent := codexPasteText()
	if len([]rune(sent)) != 1752 || len(sent) != 3552 {
		t.Fatal("fixture")
	}
	scr := fx(t, "codex_folded_paste_screen.txt")
	if !ComposerHoldsPrompt("codex", scr, sent) {
		t.Fatal("chars")
	}
	if ComposerHoldsPrompt("codex", strings.Replace(scr, "1752 chars", "3552 chars", 1), sent) {
		t.Fatal("bytes")
	}
}

func TestClaudeFoldLineCountStillDecidesAsBefore(t *testing.T) {
	if !composer.IsOurFoldedPaste("claude", "[Pasted text #7 +2 lines]", "a\nb\nc") {
		t.Fatal("2 lines")
	}
	if composer.IsOurFoldedPaste("claude", "[Pasted text #7 +3 lines]", "a\nb\nc") {
		t.Fatal("3 lines")
	}
}

func TestAZeroLengthFoldIsNeverOurs(t *testing.T) {
	if composer.IsOurFoldedPaste("codex", "[Pasted Content 0 chars]", "") {
		t.Fatal("zero")
	}
}

func TestEachCliOnlyRecognisesItsOwnFoldFormat(t *testing.T) {
	claude, sent := "[Pasted text #1 +2 lines]", "a\nb\nc"
	if !composer.IsOurFoldedPaste("claude", claude, sent) {
		t.Fatal("own")
	}
	if composer.IsOurFoldedPaste("codex", claude, sent) {
		t.Fatal("claude label in codex")
	}
	if composer.IsOurFoldedPaste("claude", "[Pasted Content 5 chars]", "abcde") {
		t.Fatal("codex label in claude")
	}
	if composer.IsOurFoldedPaste("claude", "[Pasted text #1 +3 lines]", sent) {
		t.Fatal("line count")
	}
	if composer.IsOurFoldedPaste("claude", "[Pasted text #1 +2 lines] 補一句", sent) {
		t.Fatal("typed beside")
	}
}

func TestTheCurrentClaudeFrameAndItsPlaceholderAreEmpty(t *testing.T) {
	lost := fx(t, "effort_max_lost.txt")
	state := func(s string) composer.BoxState { return composer.BoxStateFor("claude", s) }
	if state(lost) != composer.BoxEmpty {
		t.Fatal("real empty box")
	}
	for name, c := range map[string]struct {
		screen string
		want   composer.BoxState
	}{
		"nbsp":      {strings.Replace(lost, "\n❯\n", "\n❯ \r\n", 1), composer.BoxEmpty},
		"plain":     {strings.Replace(lost, "\n❯\n", "\n❯ Try \"refactor <filepath>\"\n", 1), composer.BoxNonEmpty},
		"dim":       {strings.Replace(lost, "\n❯\n", "\n❯ \x1b[2mTry \"refactor <filepath>\"\x1b[22m\n", 1), composer.BoxEmpty},
		"typed":     {strings.Replace(lost, "\n❯\n", "\n❯ Try \"refactor\" please\n", 1), composer.BoxNonEmpty},
		"one space": {strings.Replace(lost, "\n❯\n", "\n❯  \n", 1), composer.BoxEmpty},
	} {
		if got := state(c.screen); got != c.want {
			t.Fatalf("%s: got %v want %v", name, got, c.want)
		}
	}
}

func TestTheEffortMaxIncidentIsAPromptThatNeverArrived(t *testing.T) {
	if !PromptNeverReachedScreen("claude", fx(t, "effort_max_lost.txt"), []string{"think more if can be even faster"}) {
		t.Fatal("not lost")
	}
}

func TestASubmittedPromptIsNotResent(t *testing.T) {
	lost := fx(t, "effort_max_lost.txt")
	rule := strings.Repeat("─", 93)
	accepted := strings.Replace(lost, rule+"\n❯\n", "❯ think more if can be even faster\n"+rule+"\n❯\n", 1)
	sent := []string{"think more if can be even faster"}
	if accepted == lost || PromptNeverReachedScreen("claude", accepted, sent) {
		t.Fatal("accepted resent")
	}
	queued := strings.Replace(lost, "615330 tokens", "615330 tokens\n  ❯ think more if can be even faster", 1)
	if PromptNeverReachedScreen("claude", queued, sent) {
		t.Fatal("queued resent")
	}
}

func TestTextStillInTheBoxIsTheEnterNudgesJobNotAResend(t *testing.T) {
	inBox := strings.Replace(fx(t, "effort_max_lost.txt"), "\n❯\n", "\n❯ think more if can be even faster\n", 1)
	if PromptNeverReachedScreen("claude", inBox, []string{"think more if can be even faster"}) {
		t.Fatal("resent")
	}
}

func TestAPromptTooShortToLookForIsNeverResent(t *testing.T) {
	lost := fx(t, "effort_max_lost.txt")
	if PromptNeverReachedScreen("claude", lost, []string{"go"}) || PromptNeverReachedScreen("claude", lost, nil) {
		t.Fatal("resent")
	}
}

func TestALongPromptMatchesOnItsHeadEvenWhenWrapped(t *testing.T) {
	long := "please make the offline quote import even faster and report the numbers again"
	lost := fx(t, "effort_max_lost.txt")
	wrapped := strings.Replace(lost, "615330 tokens", "615330 tokens\n❯ please make the offline\n  quote import even faster", 1)
	if PromptNeverReachedScreen("claude", wrapped, []string{long}) {
		t.Fatal("wrapped resent")
	}
	if !PromptNeverReachedScreen("claude", lost, []string{long}) {
		t.Fatal("lost not resent")
	}
}

func TestAnEmptyBoxDrawnWithANoBreakSpaceIsEmpty(t *testing.T) {
	rule := strings.Repeat("─", 40)
	scr := "❯ 那不用\n  目前長這樣，優化下\n\n⏺ 先確認規則，再寫進任務說明。\n  ⎿  Interrupted · What should Claude do instead?\n\n" + rule + "\n❯ \n" + rule + "\n  hunta | pt | OP5.5 M 75%\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	if !composer.PaneAwaitsInput("claude", scr) {
		t.Fatal("awaits")
	}
	if got, ok := composer.ComposerText("claude", scr); ok {
		t.Fatalf("empty box read %q", got)
	}
	typed := strings.Replace(scr, rule+"\n❯ \n", rule+"\n❯ half typed\n", 1)
	got, ok := composer.ComposerText("claude", typed)
	some(t, got, ok, "half typed", "typed")
}

const (
	limitBanner  = "■ You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/codex/settings/usage to purchase more credits or try again at Sep 19th, 2099 6:43 PM."
	footer0155   = "  gpt-6-astra low · /private/tmp/am-g1-codex0155-cwd"
	weeklyNotice = "You hit your weekly limit."
	balanceLine  = "Turn failed: Request failed (402): Grok Build usage balance exhausted"
)

func TestOnlyALineThatStartsWithTheBannerIsALimitHit(t *testing.T) {
	for _, no := range []string{
		`daemon/src/lifecycle/screen.rs:566:    let hit = lower.contains("hit your usage limit")`,
		`daemon/src/lifecycle/screen.rs:567:        || (lower.contains("usage limit") && (lower.contains("try again") || lower.contains("upgrade to")));`,
		"  └ +ERROR: You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2099 6:43 PM.",
		"  └ ■ You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2099 6:43 PM.",
		"  └ You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2099 6:43 PM.",
		`thread 'x' panicked at src/a.rs:1:1: expected no hit: ["ERROR: You've hit your usage limit. try again later"]`,
		"後來 codex 說 You've hit your usage limit，所以我停了",
	} {
		if _, ok := screen.CodexLimitHitLine(no); ok {
			t.Fatalf("%q", no)
		}
	}
	for _, yes := range []string{
		"■ You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), or try again at Sep 19th, 2099 6:43 PM.",
		"  ■ You've hit your usage limit.",
		"ERROR: You've hit your usage limit. Upgrade to Pro, or try again at Sep 6th, 2026 3:00 PM.",
		"• You've hit your usage limit. Try again in 4 days.",
		"You've hit your usage limit.",
	} {
		if _, ok := screen.CodexLimitHitLine(yes); !ok {
			t.Fatalf("%q", yes)
		}
	}
}

func TestAWrappedBannerFollowedByTheReplyIsAQuote(t *testing.T) {
	wrapped := "■ You've hit your usage\nlimit. Upgrade to Pro\n(https://chatgpt.com/ex\nplore/pro),\nto purchase more\ncredits or try again at\n1:32 PM.\n"
	quoted := "› 讀一下這個\n\n" + wrapped + "\n• 讀完了，這是舊的紀錄。\n\n› Ask Codex to do anyt\n\n  gpt-5.6-luna max fas…\n"
	if got := screen.CodexUsageNoticeLines(quoted); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	real := "› ping\n\n" + wrapped + "\n› Ask Codex to do anyt\n\n  gpt-5.6-luna max fas…\n"
	if got := screen.CodexUsageNoticeLines(real); len(got) != 1 {
		t.Fatalf("%v", got)
	}
}

func TestTheRealBannerIsReadUnderQuotedScrollback(t *testing.T) {
	quoted := "› 讀一下這個\n\n• Ran cat notes.txt\n  " + limitBanner + "\n\n• 讀完了，這是舊的紀錄，跟現在無關。\n\n  done Aug 2 at 3:00 AM\n\n› Ask Codex to do anything\n\n" + footer0155 + "\n"
	quoted = strings.ReplaceAll(quoted, "Sep 19th, 2099 6:43 PM", "Sep 1st, 2026 1:00 AM")
	scr := strings.TrimRight(quoted, "\n") + "\n\n■ You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2099 6:43 PM.\n\n\n› Ask Codex to do anything\n\n" + footer0155 + "\n"
	lines := screen.CodexUsageNoticeLines(scr)
	if len(lines) != 1 || !strings.Contains(lines[0], "hit your usage limit") || !strings.Contains(lines[0], "2099 6:43 PM") {
		t.Fatalf("%v", lines)
	}
}

func TestIsScreenBusyRecognizesALiveSpinnerButNotAFinishedOne(t *testing.T) {
	p36 := "✽ Orchestrating… (13s · ↓ 537 tokens · thinking with high effort)\n  ⎿ Tip: Run /install-github-app to tag @claude right from your Github issues and PRs\n─────────────────────────────────────────────────────────────────────────────\n❯\n─────────────────────────────────────────────────────────────────────────────\n  eddie | mixture-tracker | OP5.5 H 35% | ...\n"
	if !IsScreenBusy(nil, p36) {
		t.Fatal("orchestrating")
	}
	for _, no := range []string{"✻ Crunched for 9s · done 11:35 PM\n❯ \n", "────────────────────\n❯ \n────────────────────\n", "使用者貼了一句 Thinking (about X)\n"} {
		if IsScreenBusy(nil, no) {
			t.Fatalf("%q", no)
		}
	}
	if !IsScreenBusy(nil, "• Reviewing (1h 02m 03s • ctrl + c to interrupt)\n") {
		t.Fatal("codex")
	}
	if !IsScreenBusy(nil, "✢ Baking… (3m 18s · ↓ 11.0k tokens)\n❯\n") {
		t.Fatal("baking")
	}
}

func TestGrokSourceLinesAreNotLimitHits(t *testing.T) {
	for _, l := range []string{
		`daemon/src/lifecycle/screen.rs:439:        || low.contains("you hit your weekly limit")`,
		`+  ┃  Turn failed: Request failed (402): Grok Build usage balance exhausted`,
		`thread 'x' panicked at src/a.rs:1:1: expected no hit: ["You hit your weekly limit."]`,
		`    assert!(lines.iter().any(|l| l.contains("usage balance exhausted")), "{lines:?}");`,
		"Request failed (402): Grok Build usage balance exhausted",
		"The 402 error says usage balance exhausted, so you hit your weekly limit.",
	} {
		if n, ok := screen.GrokLimitHitLine(l); ok {
			t.Fatalf("%q -> %q", l, n)
		}
	}
	for _, l := range []string{
		"  ┃  You hit your weekly limit.",
		"  ┃  You've hit your weekly limit.",
		"  ┃  " + balanceLine,
	} {
		if _, ok := screen.GrokLimitHitLine(l); !ok {
			t.Fatalf("%q", l)
		}
	}
}
